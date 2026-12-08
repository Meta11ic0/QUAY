package okx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	"github.com/coder/websocket"
)

const (
	DefaultWSURL = "wss://ws.okx.com/ws/v5/business"
	liveChannel  = "candle1m"
	liveID       = "paper1"
	liveRequest  = `{"id":"paper1","op":"subscribe","args":[{"channel":"candle1m","instId":"BTC-USDT"}]}`
	frameLimit   = 1 << 20
	queueSize    = 16
	handshake    = 10 * time.Second
	quietLimit   = 20 * time.Second
	pongLimit    = 10 * time.Second
	barLimit     = 120 * time.Second
)

// ParseWSURL 校验公开实时端点，错误消息不回显原始地址。
func ParseWSURL(raw string) (*url.URL, *domain.Fault) {
	if raw == "" {
		raw = DefaultWSURL
	}
	u, err := url.Parse(raw)
	if err == nil && len(raw) <= 2048 && u.Scheme == "wss" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && !strings.Contains(raw, "#") {
		if _, fault := ParseBaseURL("https://" + u.Host); fault == nil {
			return u, nil
		}
	}
	return nil, domain.NewFault(domain.FaultUsage, "ws_url", "",
		"--ws-url 须为无凭据、查询或片段的 wss:// 地址")
}

// LiveInput 是实时订阅的输入。Client、Now 和 Timer 可由协议测试注入。
type LiveInput struct {
	URL     string
	MaxBars int
	Client  *http.Client
	Now     func() time.Time
	Timer   func(time.Duration) clock.Timer
	// Subscribed 可选：每个连接的订阅确认被接受时调用一次，供调用者提示进度。
	Subscribed func()
}

// LiveStats 汇总一次会话内各连接的消息与接受计数。
type LiveStats struct {
	Accepted, Duplicates, Unconfirmed int
	BeforeAck, OtherStream, Pongs     int
	Attempts                          int // 发起过的连接数，含失败的
}

// LiveFrame 保存 WebSocket 的消息和读完时刻。一个消息内的所有根共享它。
type LiveFrame struct {
	ReceivedAtMS int64
	Body         []byte
}

// StreamLive 按时间顺序把最终 K 线交给 accept。直到回调成功才推进水位。
// first 标记本帧首次接受，供调用者只归档原文一次。
// 上层负责输入持久化和模拟账户，StreamLive 不持有任何输出文件。
func StreamLive(ctx context.Context, in LiveInput, accept func(LiveFrame, domain.Candle, bool) error) (LiveStats, error) {
	if in.Now == nil || in.Timer == nil || accept == nil {
		return LiveStats{}, domain.NewFault(domain.FaultInternal, domain.ReasonEngineInvariant, "",
			"实时订阅缺少时钟、定时器或数据接收回调")
	}
	s := liveSession{in: in, seen: make(map[int64]domain.Candle), accept: accept}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		s.stats.Attempts++
		err = s.connect(ctx)
		if ctx.Err() != nil {
			return s.stats, ctx.Err()
		}
		var fault *domain.Fault
		if err == nil || ctx.Err() != nil || s.stats.Accepted != 0 ||
			!errors.As(err, &fault) || fault.Kind != domain.FaultUpstream || attempt == 2 {
			break
		}
		timer := in.Timer(time.Duration(attempt+1) * time.Second)
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-timer.Done():
		}
		timer.Stop()
		if ctx.Err() != nil {
			break
		}
	}
	return s.stats, err
}

type liveSession struct {
	in     LiveInput
	stats  LiveStats
	seen   map[int64]domain.Candle
	last   domain.Candle
	accept func(LiveFrame, domain.Candle, bool) error
}

type livePacket struct {
	at   time.Time
	body []byte
	kind websocket.MessageType
	err  error
}

func liveFault(reason, format string, args ...any) *domain.Fault {
	return domain.NewFault(domain.FaultUpstream, reason, "WebSocket candle1m", "OKX 实时行情："+format, args...)
}

func (s *liveSession) connect(ctx context.Context) error {
	client := &http.Client{}
	if s.in.Client != nil {
		client.Transport = s.in.Client.Transport
		client.Timeout = s.in.Client.Timeout
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	dialCtx, cancelDial := context.WithTimeout(ctx, handshake)
	conn, _, err := websocket.Dial(dialCtx, s.in.URL, &websocket.DialOptions{HTTPClient: client})
	cancelDial()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return liveFault(domain.ReasonUpstreamNetwork, "握手失败")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(frameLimit)
	subCtx, cancelSub := context.WithTimeout(ctx, handshake)
	err = conn.Write(subCtx, websocket.MessageText, []byte(liveRequest))
	cancelSub()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return liveFault(domain.ReasonUpstreamNetwork, "发送订阅失败")
	}

	readCtx, stop := context.WithCancel(ctx)
	defer stop()
	packets := make(chan livePacket, queueSize)
	overflow := make(chan struct{})
	go s.readPackets(readCtx, conn, packets, overflow)
	return s.consume(ctx, conn, packets, overflow)
}

func (s *liveSession) readPackets(ctx context.Context, conn *websocket.Conn, packets chan<- livePacket, overflow chan<- struct{}) {
	for {
		kind, body, err := conn.Read(ctx)
		p := livePacket{at: s.in.Now(), body: body, kind: kind, err: err}
		select {
		case <-ctx.Done():
			return
		case packets <- p:
		default:
			close(overflow)
			return
		}
		if err != nil {
			return
		}
	}
}

func (s *liveSession) consume(ctx context.Context, conn *websocket.Conn, packets <-chan livePacket, overflow <-chan struct{}) error {
	var subscribed, waitingPong bool
	var lastBar, pongDue time.Time
	ackDue := s.in.Now().Add(handshake)
	lastFrame := s.in.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-overflow:
			return liveFault(domain.ReasonUpstreamNetwork, "等待处理的行情帧已满")
		default:
		}
		deadline := ackDue
		if subscribed {
			deadline = lastFrame.Add(quietLimit)
			if waitingPong {
				deadline = pongDue
			}
			barDue := lastBar.Add(barLimit)
			if barDue.Before(deadline) {
				deadline = barDue
			}
		}
		timer := s.in.Timer(max(0, deadline.Sub(s.in.Now())))
		var p livePacket
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-overflow:
			timer.Stop()
			return liveFault(domain.ReasonUpstreamNetwork, "等待处理的行情帧已满")
		case p = <-packets:
		case <-timer.Done():
			// 已读完且排队的帧仍按实际接收时间判断。
			select {
			case p = <-packets:
			default:
				p.at = s.in.Now()
			}
		}
		timer.Stop()
		if err := liveBoundary(ctx, overflow); err != nil {
			return err
		}
		if !subscribed && !p.at.Before(ackDue) {
			return liveFault(domain.ReasonUpstreamTimeout, "等待订阅确认超时")
		}
		if subscribed && !p.at.Before(lastBar.Add(barLimit)) {
			return liveFault(domain.ReasonUpstreamTimeout, "120 秒没有收到新收盘 K 线")
		}
		if waitingPong && !p.at.Before(pongDue) {
			return liveFault(domain.ReasonUpstreamTimeout, "等待文本 pong 超时")
		}
		if errors.Is(p.err, websocket.ErrMessageTooBig) {
			return liveFault(domain.ReasonUpstreamBodyTooLarge, "帧超过 1 MiB")
		}
		if p.err != nil {
			return liveFault(domain.ReasonUpstreamNetwork, "连接中断：%s",
				domain.CleanText(p.err.Error(), domain.MaxShortEchoBytes))
		}
		if p.kind == 0 {
			if subscribed && !waitingPong && !p.at.Before(lastFrame.Add(quietLimit)) {
				writeCtx, stop := context.WithTimeout(ctx, pongLimit)
				err := conn.Write(writeCtx, websocket.MessageText, []byte("ping"))
				stop()
				if err != nil {
					return liveFault(domain.ReasonUpstreamNetwork, "发送文本 ping 失败")
				}
				waitingPong, pongDue = true, s.in.Now().Add(pongLimit)
			}
			continue
		}
		if p.kind != websocket.MessageText {
			return liveFault(domain.ReasonUpstreamBadResponse, "收到非文本帧")
		}
		lastFrame = p.at
		if string(p.body) == "pong" {
			s.stats.Pongs++
			waitingPong = false
			continue
		}
		m, err := parseLivePacket(p.body)
		if err != nil {
			return err
		}
		switch m.event {
		case "error":
			return liveFault(m.reason, "业务错误 code=%s", echoShort(m.code))
		case "notice":
			return liveFault(domain.ReasonUpstreamNetwork, "收到断连通知 code=%s", echoShort(m.code))
		case "subscribe":
			if m.matches && m.id == liveID && !subscribed {
				subscribed, lastBar = true, p.at
				if s.in.Subscribed != nil {
					s.in.Subscribed()
				}
			}
		case "":
			switch {
			case !subscribed:
				s.stats.BeforeAck++
			case !m.matches:
				s.stats.OtherStream++
			default:
				rows, err := parseLiveRows(m.data)
				if err != nil {
					return err
				}
				before := s.stats.Accepted
				done, err := s.apply(ctx, overflow, p, rows)
				if err != nil || done {
					return err
				}
				if s.stats.Accepted > before {
					lastBar = p.at
				}
			}
		}
	}
}

func liveRowFault(reason, where, message string) *domain.Fault {
	return domain.NewFault(domain.FaultInput, reason, where, "OKX 实时行情：%s", message)
}

func liveBoundary(ctx context.Context, overflow <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-overflow:
		return liveFault(domain.ReasonUpstreamNetwork, "等待处理的行情帧已满")
	default:
		return nil
	}
}

func (s *liveSession) apply(ctx context.Context, overflow <-chan struct{}, p livePacket, rows []liveRow) (bool, error) {
	received := p.at.UnixMilli()
	frame := LiveFrame{ReceivedAtMS: received, Body: p.body}
	first := true
	for _, item := range rows {
		if err := liveBoundary(ctx, overflow); err != nil {
			return false, err
		}
		row, fault := parseRow(item.raw, 0)
		where := fmt.Sprintf("frame row %d", item.index+1)
		if fault != nil {
			return false, liveRowFault(fault.reason, where, fault.detail)
		}
		if !row.Confirmed {
			s.stats.Unconfirmed++
			continue
		}
		bar := domain.Candle{OpenTimeMS: row.OpenMS, CloseTimeMS: row.OpenMS + domain.BarMs,
			Open: row.Open, High: row.High, Low: row.Low, Close: row.Close, Volume: row.Volume}
		if old, ok := s.seen[row.OpenMS]; ok {
			if bar.Open != old.Open || bar.High != old.High || bar.Low != old.Low || bar.Close != old.Close || bar.Volume != old.Volume {
				return false, liveRowFault(domain.ReasonDataConflict, where, fmt.Sprintf("同键最终 K 线内容冲突（%d）", row.OpenMS))
			}
			s.stats.Duplicates++
			continue
		}
		if s.stats.Accepted != 0 && bar.OpenTimeMS < s.last.CloseTimeMS {
			return false, liveRowFault(domain.ReasonDataBadRow, where, fmt.Sprintf("收到未知旧 K 线（%d）", row.OpenMS))
		}
		if s.stats.Accepted != 0 && bar.OpenTimeMS != s.last.CloseTimeMS {
			return false, liveFault(domain.ReasonUpstreamNetwork, "收盘 K 线缺分钟，期望 %d，收到 %d", s.last.CloseTimeMS, bar.OpenTimeMS)
		}
		if received <= 0 {
			return false, liveRowFault(domain.ReasonDataBadRow, where, "接收时间须为正")
		}
		if received-bar.CloseTimeMS >= barLimit.Milliseconds() {
			return false, liveFault(domain.ReasonUpstreamTimeout, "收到过期 K 线（开盘 %d，接收 %d）", row.OpenMS, received)
		}
		bar.ReceivedAtMS = received
		bar.AvailableAtMS = max(received, bar.CloseTimeMS, s.last.AvailableAtMS)
		if err := s.accept(frame, bar, first); err != nil {
			return false, err
		}
		first = false
		s.last = bar
		s.seen[row.OpenMS] = bar
		s.stats.Accepted++
		if s.in.MaxBars > 0 && s.stats.Accepted == s.in.MaxBars {
			return true, liveBoundary(ctx, overflow)
		}
	}
	return false, nil
}
