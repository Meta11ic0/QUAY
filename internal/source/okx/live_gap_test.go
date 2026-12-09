package okx

// S6-4 补的协议层用例：订阅确认超时、业务错误与断连通知、首根前停滞、重复帧不刷新停滞水位、
// 读队列已满、非文本帧与重复确认、畸形帧、墙钟回拨、过期边界、进度回调与连接尝试计数、订阅写入失败。
// 墙钟与定时器都由测试控制：时钟只在测试里推进，定时器由测试触发放到点；
// 每个用例都断言实际连接数，免得把重连当成正常收尾。

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"github.com/coder/websocket"
)

const liveBase = int64(180_000) // 首根（开盘 120000）收盘的时刻

type liveClock struct {
	now    atomic.Int64
	timers chan observedLiveTimer
}

func newLiveClock(at int64) *liveClock {
	c := &liveClock{timers: make(chan observedLiveTimer, 256)}
	c.now.Store(at)
	return c
}

func (c *liveClock) Now() time.Time { return time.UnixMilli(c.now.Load()) }

func (c *liveClock) Timer(d time.Duration) clock.Timer {
	t := observedLiveTimer{delay: d, ch: make(chan time.Time, 1)}
	c.timers <- t
	return t
}

// fire 让定时器到点：墙钟按它的时长前进。
func (c *liveClock) fire(t observedLiveTimer) {
	c.now.Add(t.delay.Milliseconds())
	t.ch <- c.Now()
}

// liveBackoff 报告定时器是不是首根前的重试间隔（1 秒、2 秒）。
func liveBackoff(t observedLiveTimer) bool {
	return t.delay == time.Second || t.delay == 2*time.Second
}

// liveByFrames 用于靠帧结束会话的用例：只放行重试间隔，其余定时器不到点。
func liveByFrames(c *liveClock) func(observedLiveTimer) {
	return func(t observedLiveTimer) {
		if liveBackoff(t) {
			c.fire(t)
		}
	}
}

// liveByClock 让每个定时器一创建就到点，用于不应答订阅的桩。
func liveByClock(c *liveClock) func(observedLiveTimer) {
	return func(t observedLiveTimer) { c.fire(t) }
}

// liveDrive 逐个处置被测代码创建的定时器，直到会话返回。
func liveDrive(t *testing.T, c *liveClock, ended <-chan struct{}, handle func(observedLiveTimer)) {
	t.Helper()
	for {
		select {
		case tm := <-c.timers:
			if handle != nil {
				handle(tm)
			}
		case <-ended:
			return
		case <-time.After(5 * time.Second):
			t.Fatal("等待定时器或会话返回超时")
		}
	}
}

// liveNextTimer 等被测代码创建下一只定时器；会话先结束就失败。
func liveNextTimer(t *testing.T, c *liveClock, ended <-chan struct{}) observedLiveTimer {
	t.Helper()
	select {
	case tm := <-c.timers:
		return tm
	case <-ended:
		t.Fatal("会话提前结束")
	case <-time.After(5 * time.Second):
		t.Fatal("没有等到下一只定时器")
	}
	return observedLiveTimer{}
}

type liveResult struct {
	stats LiveStats
	bars  []domain.Candle
	err   error
}

// liveStart 在后台跑一次 StreamLive 并收集接受的 K 线；ended 在会话返回后关闭。
func liveStart(t *testing.T, in LiveInput, c *liveClock) (<-chan liveResult, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	results := make(chan liveResult, 1)
	ended := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(2 * time.Second):
			t.Error("取消后实时会话仍未退出")
		}
	})
	go func() {
		defer close(ended)
		in.Now, in.Timer = c.Now, c.Timer
		var bars []domain.Candle
		stats, err := StreamLive(ctx, in, func(_ LiveFrame, bar domain.Candle, _ bool) error {
			bars = append(bars, bar)
			return nil
		})
		results <- liveResult{stats: stats, bars: bars, err: err}
	}()
	return results, ended
}

func liveFinish(t *testing.T, results <-chan liveResult) liveResult {
	t.Helper()
	select {
	case got := <-results:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("会话没有返回")
		return liveResult{}
	}
}

// liveFaultOf 取会话错误对应的上游故障，取不到就报错。
func liveFaultOf(t *testing.T, err error) *domain.Fault {
	t.Helper()
	var fault *domain.Fault
	if !errors.As(err, &fault) || fault.Kind != domain.FaultUpstream {
		t.Fatalf("不是上游故障: %v", err)
	}
	return fault
}

// liveWaitConns 等连接计数到位：末次连接的订阅请求可能在会话返回之后才被桩读到。
func liveWaitConns(t *testing.T, conns *atomic.Int32, want int32) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); conns.Load() < want; {
		if time.Now().After(deadline) {
			t.Fatalf("连接数 %d，期望 %d", conns.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func liveWS(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func liveWrite(conn *websocket.Conn, kind websocket.MessageType, frame string) error {
	return conn.Write(context.Background(), kind, []byte(frame))
}

// liveStub 起一个 WebSocket 桩：读完订阅后调用 serve，n 是第几条连接。返回连接计数。
func liveStub(t *testing.T, serve func(n int32, conn *websocket.Conn)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		serve(conns.Add(1), conn)
	}))
	t.Cleanup(srv.Close)
	return srv, &conns
}

// livePump 是逐帧桩：每条连接读完订阅就回确认，之后由测试经 send 一次放一帧。
// 每一步只放一帧、再等被测代码建下一只定时器，定时器流里就不会混进一建好就被停掉的定时器。
type livePump struct {
	url      string
	conns    atomic.Int32
	pings    atomic.Int32
	pingRead chan struct{}
	tx       atomic.Pointer[chan string]
}

func newLivePump(t *testing.T, answerPing bool) *livePump {
	t.Helper()
	p := &livePump{pingRead: make(chan struct{}, 16)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		// 先登记本连接的出口再回确认：测试看到确认之后的定时器时，出口一定已是本连接的。
		tx := make(chan string, 16)
		p.tx.Store(&tx)
		p.conns.Add(1)
		if err := liveWrite(conn, websocket.MessageText, ack); err != nil {
			return
		}
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			for {
				_, body, err := conn.Read(context.Background())
				if err != nil {
					return
				}
				if string(body) == "ping" {
					p.pings.Add(1)
					p.pingRead <- struct{}{}
					if answerPing {
						tx <- "pong"
					}
				}
			}
		}()
		for {
			select {
			case frame := <-tx:
				if err := liveWrite(conn, websocket.MessageText, frame); err != nil {
					return
				}
			case <-closed:
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	p.url = liveWS(srv)
	return p
}

func (p *livePump) send(frame string) { (*p.tx.Load()) <- frame }

func TestLiveAckTimeout(t *testing.T) {
	const (
		noID    = `{"event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`
		otherID = `{"id":"other","event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`
	)
	wantTimeout := func(t *testing.T, got liveResult, conns *atomic.Int32, beforeAck int) {
		t.Helper()
		liveWaitConns(t, conns, 3)
		fault := liveFaultOf(t, got.err)
		if fault.Reason != domain.ReasonUpstreamTimeout || !strings.Contains(fault.Message, "等待订阅确认超时") {
			t.Fatalf("stream: %+v, %v", got.stats, got.err)
		}
		if conns.Load() != 3 || got.stats.Attempts != 3 || got.stats.Accepted != 0 || got.stats.BeforeAck != beforeAck {
			t.Fatalf("conns=%d stats=%+v", conns.Load(), got.stats)
		}
	}
	for _, tc := range []struct{ name, reply string }{{"不发确认", ""}, {"确认缺id", noID}, {"确认id不符", otherID}} {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan struct{}, 3)
			srv, conns := liveStub(t, func(_ int32, conn *websocket.Conn) {
				if tc.reply != "" {
					if err := liveWrite(conn, websocket.MessageText, tc.reply); err != nil {
						return
					}
				}
				ready <- struct{}{}
				_, _, _ = conn.Read(context.Background())
			})
			c := newLiveClock(liveBase)
			results, ended := liveStart(t, LiveInput{URL: liveWS(srv)}, c)
			liveDrive(t, c, ended, func(tm observedLiveTimer) {
				if liveBackoff(tm) {
					c.fire(tm)
					return
				}
				if tm.delay != handshake {
					t.Fatalf("确认期限=%s", tm.delay)
				}
				select {
				case <-ready:
				case <-time.After(2 * time.Second):
					t.Fatal("桩未读到订阅")
				}
				if tc.reply != "" {
					// 第二只期限说明消费者已处理这条无效确认；此时才推进到超时。
					tm = liveNextTimer(t, c, ended)
					if tm.delay != handshake {
						t.Fatalf("无效确认后期限=%s", tm.delay)
					}
				}
				c.fire(tm)
			})
			wantTimeout(t, liveFinish(t, results), conns, 0)
		})
	}
	t.Run("只发数据帧", func(t *testing.T) {
		atFive := make(chan struct{})
		srv, conns := liveStub(t, func(n int32, conn *websocket.Conn) {
			if n == 1 {
				<-atFive
				_ = liveWrite(conn, websocket.MessageText, liveTestData(Instrument, liveTestRow(120_000, "1")))
			}
			_, _, _ = conn.Read(context.Background())
		})
		c := newLiveClock(liveBase)
		results, ended := liveStart(t, LiveInput{URL: liveWS(srv)}, c)
		checked := false
		liveDrive(t, c, ended, func(tm observedLiveTimer) {
			if !checked {
				// 第一条连接的第一只定时器是 10 秒的订阅确认期限。第 5 秒到了一帧数据：
				// 期限不得被它延长，此后剩下的等待须恰是 5 秒。
				checked = true
				if tm.delay != handshake {
					t.Fatalf("第一只定时器是 %s，不是订阅确认期限", tm.delay)
				}
				c.now.Add(5_000)
				close(atFive)
				tm = liveNextTimer(t, c, ended)
				if tm.delay != 5*time.Second {
					t.Fatalf("确认前的数据帧之后的等待是 %s，期限被改动", tm.delay)
				}
			}
			c.fire(tm)
		})
		wantTimeout(t, liveFinish(t, results), conns, 1)
	})
}

func TestLiveServerErrorAndNotice(t *testing.T) {
	const (
		rateLimited = `{"event":"error","msg":"too many requests","code":"50011"}`
		business    = `{"event":"error","msg":"candle1m wrong","code":"60012"}`
		notice      = `{"event":"notice","msg":"disconnecting","code":"64003"}`
	)
	for _, tc := range []struct {
		name, frame, code, reason string
		afterBar                  bool
		wantConns                 int32
	}{
		{"首根前限流", rateLimited, "50011", domain.ReasonUpstreamRateLimited, false, 3},
		{"首根前业务错误", business, "60012", domain.ReasonUpstreamBusiness, false, 3},
		{"首根前断连通知", notice, "64003", domain.ReasonUpstreamNetwork, false, 3},
		{"首根后限流", rateLimited, "50011", domain.ReasonUpstreamRateLimited, true, 1},
		{"首根后业务错误", business, "60012", domain.ReasonUpstreamBusiness, true, 1},
		{"首根后断连通知", notice, "64003", domain.ReasonUpstreamNetwork, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, conns := liveStub(t, func(_ int32, conn *websocket.Conn) {
				frames := []string{ack}
				if tc.afterBar {
					frames = append(frames, liveTestData(Instrument, liveTestRow(120_000, "1")))
				}
				for _, frame := range append(frames, tc.frame) {
					if err := liveWrite(conn, websocket.MessageText, frame); err != nil {
						return
					}
				}
				_, _, _ = conn.Read(context.Background())
			})
			c := newLiveClock(liveBase + 123)
			results, ended := liveStart(t, LiveInput{URL: liveWS(srv)}, c)
			liveDrive(t, c, ended, liveByFrames(c))
			got := liveFinish(t, results)
			fault := liveFaultOf(t, got.err)
			if fault.Reason != tc.reason || !strings.Contains(fault.Message, `code="`+tc.code+`"`) {
				t.Fatalf("stream: %+v, %v", got.stats, got.err)
			}
			// 消息只带业务码，不回显上游的 msg 原文。
			for _, text := range []string{"too many requests", "candle1m wrong", "disconnecting"} {
				if strings.Contains(got.err.Error(), text) {
					t.Fatalf("回显了上游原文: %v", got.err)
				}
			}
			wantAccepted := 0
			if tc.afterBar {
				wantAccepted = 1
			}
			liveWaitConns(t, conns, tc.wantConns)
			if conns.Load() != tc.wantConns || got.stats.Attempts != int(tc.wantConns) || got.stats.Accepted != wantAccepted {
				t.Fatalf("conns=%d stats=%+v", conns.Load(), got.stats)
			}
		})
	}
}

func TestLiveStallBeforeFirstBar(t *testing.T) {
	const unconfirmedFrame = `{"arg":{"channel":"candle1m","instId":"BTC-USDT"},"data":[["120000","100","101","99","100","1","0","100","0"]]}`
	t.Run("未确认行不断但一根不收盘", func(t *testing.T) {
		p := newLivePump(t, false)
		c := newLiveClock(liveBase)
		results, ended := liveStart(t, LiveInput{URL: p.url}, c)
		puffs := 0
		liveDrive(t, c, ended, func(tm observedLiveTimer) {
			switch {
			case liveBackoff(tm):
				c.fire(tm)
			case tm.delay == handshake:
				// 订阅确认期限：确认一到就被停掉，不到点。
			case tm.delay == quietLimit:
				// 每 15 秒来一帧未完成行：帧不断（不发 ping），收盘水位不动。
				puffs++
				if puffs > 25 {
					t.Fatalf("第 %d 帧之后会话仍没有停滞", puffs)
				}
				c.now.Add(15_000)
				p.send(unconfirmedFrame)
			default:
				c.fire(tm)
			}
		})
		got := liveFinish(t, results)
		fault := liveFaultOf(t, got.err)
		if fault.Reason != domain.ReasonUpstreamTimeout || !strings.Contains(fault.Message, "120 秒没有收到新收盘 K 线") {
			t.Fatalf("stream: %+v, %v", got.stats, got.err)
		}
		if p.conns.Load() != 3 || got.stats.Attempts != 3 || got.stats.Accepted != 0 || got.stats.Unconfirmed != 21 || got.stats.Pongs != 0 {
			t.Fatalf("conns=%d stats=%+v", p.conns.Load(), got.stats)
		}
		if elapsed := c.now.Load() - liveBase; elapsed != 3*120_000+3_000 {
			t.Fatalf("墙钟走了 %d 毫秒", elapsed)
		}
	})
	t.Run("确认后一帧不发则等pong超时", func(t *testing.T) {
		p := newLivePump(t, false)
		c := newLiveClock(liveBase)
		results, ended := liveStart(t, LiveInput{URL: p.url}, c)
		skipHandshake := true
		liveDrive(t, c, ended, func(tm observedLiveTimer) {
			switch {
			case liveBackoff(tm):
				c.fire(tm)
				skipHandshake = true
			case skipHandshake && tm.delay == handshake:
				skipHandshake = false
			case tm.delay == pongLimit:
				// 先让桩确实读走本连接的 ping，再推进 pong 截止。
				select {
				case <-p.pingRead:
				case <-time.After(2 * time.Second):
					t.Fatal("桩没有读到文本 ping")
				}
				c.fire(tm)
			default:
				c.fire(tm)
			}
		})
		got := liveFinish(t, results)
		fault := liveFaultOf(t, got.err)
		if fault.Reason != domain.ReasonUpstreamTimeout || !strings.Contains(fault.Message, "等待文本 pong 超时") {
			t.Fatalf("stream: %+v, %v", got.stats, got.err)
		}
		if p.conns.Load() != 3 || got.stats.Attempts != 3 || got.stats.Accepted != 0 || got.stats.Pongs != 0 || p.pings.Load() != 3 {
			t.Fatalf("conns=%d pings=%d stats=%+v", p.conns.Load(), p.pings.Load(), got.stats)
		}
		if elapsed := c.now.Load() - liveBase; elapsed != 3*(quietLimit+pongLimit).Milliseconds()+3_000 {
			t.Fatalf("墙钟走了 %d 毫秒", elapsed)
		}
	})
}

func TestLiveDuplicateDoesNotRefreshStall(t *testing.T) {
	first := liveTestData(Instrument, liveTestRow(120_000, "1"))
	p := newLivePump(t, false)
	const start = liveBase + 123
	c := newLiveClock(start)
	results, ended := liveStart(t, LiveInput{URL: p.url}, c)
	primed, dups := false, 0
	liveDrive(t, c, ended, func(tm observedLiveTimer) {
		switch {
		case liveBackoff(tm):
			c.fire(tm)
		case tm.delay == handshake:
		case tm.delay == quietLimit && !primed:
			primed = true
			p.send(first)
		case tm.delay == quietLimit:
			// 每 15 秒重复一次首根：帧不断，收盘水位不动。
			dups++
			if dups > 12 {
				t.Fatalf("第 %d 个重复帧之后会话仍没有停滞", dups)
			}
			c.now.Add(15_000)
			p.send(first)
		default:
			c.fire(tm)
		}
	})
	got := liveFinish(t, results)
	fault := liveFaultOf(t, got.err)
	if fault.Reason != domain.ReasonUpstreamTimeout || !strings.Contains(fault.Message, "120 秒没有收到新收盘 K 线") {
		t.Fatalf("stream: %+v, %v", got.stats, got.err)
	}
	if p.conns.Load() != 1 || got.stats.Accepted != 1 || got.stats.Duplicates != 7 || dups != 7 {
		t.Fatalf("conns=%d dups=%d stats=%+v", p.conns.Load(), dups, got.stats)
	}
	if elapsed := c.now.Load() - start; elapsed != 120_000 {
		t.Fatalf("墙钟走了 %d 毫秒，停滞时刻不是首根之后 120 秒", elapsed)
	}
}

// 确定性核对读队列溢出及消费者两处检查；整体 StreamLive 队列溢出尚无直接实测。
func TestLiveQueueOverflow(t *testing.T) {
	t.Run("读侧队列满后关闭overflow", func(t *testing.T) {
		srv, _ := liveStub(t, func(_ int32, conn *websocket.Conn) {
			for range queueSize + 1 {
				if err := liveWrite(conn, websocket.MessageText, ack); err != nil {
					return
				}
			}
			_, _, _ = conn.Read(context.Background())
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, liveWS(srv), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		if err := liveWrite(conn, websocket.MessageText, liveRequest); err != nil {
			t.Fatal(err)
		}
		packets := make(chan livePacket, queueSize)
		overflow, ended := make(chan struct{}), make(chan struct{})
		s := liveSession{in: LiveInput{Now: func() time.Time { return time.UnixMilli(liveBase) }}}
		go func() { defer close(ended); s.readPackets(ctx, conn, packets, overflow) }()
		select {
		case <-overflow:
		case <-ctx.Done():
			t.Fatal("读侧未报告队列溢出")
		}
		select {
		case <-ended:
		case <-ctx.Done():
			t.Fatal("读侧溢出后未退出")
		}
		if len(packets) != queueSize {
			t.Fatalf("排队帧数=%d", len(packets))
		}
	})
	for _, initial := range []bool{true, false} {
		name := "在等待帧时溢出"
		if initial {
			name = "已有溢出优先于排队帧"
		}
		t.Run(name, func(t *testing.T) {
			packets := make(chan livePacket, 1)
			overflow := make(chan struct{})
			// 两处发溢出信号共用一个 Once：桩自己保证只关一次，被测代码的 select 走到哪个分支都不会 panic。
			var overflowOnce sync.Once
			signalOverflow := func() { overflowOnce.Do(func() { close(overflow) }) }
			if initial {
				packets <- livePacket{at: time.UnixMilli(liveBase), body: []byte(ack), kind: websocket.MessageText}
				signalOverflow()
			}
			var calls int
			s := liveSession{in: LiveInput{Now: func() time.Time { return time.UnixMilli(liveBase) }, Timer: func(d time.Duration) clock.Timer {
				calls++
				signalOverflow()
				return observedLiveTimer{delay: d, ch: make(chan time.Time)}
			}}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := s.consume(ctx, nil, packets, overflow)
			fault := liveFaultOf(t, err)
			if fault.Reason != domain.ReasonUpstreamNetwork || !strings.Contains(fault.Message, "等待处理的行情帧已满") {
				t.Fatalf("consume: %v", err)
			}
			if initial && (calls != 0 || len(packets) != 1) {
				t.Fatalf("未优先检查溢出: timers=%d packets=%d", calls, len(packets))
			}
			if !initial && calls != 1 {
				t.Fatalf("等待分支定时器数=%d", calls)
			}
		})
	}
}

func TestLiveBinaryFrameAndRepeatedAck(t *testing.T) {
	for _, afterBar := range []bool{false, true} {
		name := "非文本帧在首根前"
		wantConns := int32(3)
		if afterBar {
			name, wantConns = "非文本帧在首根后", 1
		}
		t.Run(name, func(t *testing.T) {
			srv, conns := liveStub(t, func(_ int32, conn *websocket.Conn) {
				frames := []string{ack}
				if afterBar {
					frames = append(frames, liveTestData(Instrument, liveTestRow(120_000, "1")))
				}
				for _, frame := range frames {
					if err := liveWrite(conn, websocket.MessageText, frame); err != nil {
						return
					}
				}
				_ = liveWrite(conn, websocket.MessageBinary, "x")
				_, _, _ = conn.Read(context.Background())
			})
			c := newLiveClock(liveBase + 123)
			results, ended := liveStart(t, LiveInput{URL: liveWS(srv)}, c)
			liveDrive(t, c, ended, liveByFrames(c))
			got := liveFinish(t, results)
			fault := liveFaultOf(t, got.err)
			wantAccepted := 0
			if afterBar {
				wantAccepted = 1
			}
			if fault.Reason != domain.ReasonUpstreamBadResponse || !strings.Contains(fault.Message, "收到非文本帧") {
				t.Fatalf("stream: %+v, %v", got.stats, got.err)
			}
			liveWaitConns(t, conns, wantConns)
			if conns.Load() != wantConns || got.stats.Accepted != wantAccepted {
				t.Fatalf("conns=%d stats=%+v", conns.Load(), got.stats)
			}
		})
	}
	t.Run("重复确认不再生效", func(t *testing.T) {
		p := newLivePump(t, true)
		const start = liveBase + 123
		c := newLiveClock(start)
		results, ended := liveStart(t, LiveInput{URL: p.url}, c)
		sent, quiets := false, 0
		liveDrive(t, c, ended, func(tm observedLiveTimer) {
			switch {
			case tm.delay == handshake:
				// 建连后的订阅确认期限；确认一到就被停掉。
			case tm.delay == pongLimit:
				// 等 pong 回来，之后会新建 20 秒的定时器；这只不到点。
			case !sent && tm.delay == quietLimit:
				p.send(liveTestData(Instrument, liveTestRow(120_000, "1")))
				sent = true
			case tm.delay == quietLimit && quiets == 3:
				// 第 60 秒（第三次 ping 的 pong 回来之后）：夹带一次重复的订阅确认。
				quiets++
				p.send(ack)
				tm = liveNextTimer(t, c, ended)
				if tm.delay != quietLimit {
					t.Fatalf("重复确认之后的等待是 %s", tm.delay)
				}
				c.fire(tm)
			default:
				if tm.delay == quietLimit {
					quiets++
				}
				c.fire(tm)
			}
		})
		got := liveFinish(t, results)
		fault := liveFaultOf(t, got.err)
		if fault.Reason != domain.ReasonUpstreamTimeout || !strings.Contains(fault.Message, "120 秒没有收到新收盘 K 线") {
			t.Fatalf("stream: %+v, %v", got.stats, got.err)
		}
		if elapsed := c.now.Load() - start; elapsed != 120_000 {
			t.Fatalf("墙钟走了 %d 毫秒：重复确认刷新了收盘水位", elapsed)
		}
		if p.conns.Load() != 1 || got.stats.Accepted != 1 || got.stats.Pongs != 5 {
			t.Fatalf("conns=%d stats=%+v", p.conns.Load(), got.stats)
		}
	})
}

func TestLiveMalformedFrames(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"非UTF-8", bytes.Replace([]byte(`{"event":"x"}`), []byte("x"), []byte{0xff}, 1)},
		{"非JSON", []byte("not json")},
		{"顶层数组", []byte(`[{"event":"error","code":"50011"}]`)},
		{"event不是字符串", []byte(`{"event":1}`)},
		{"event为空串", []byte(`{"event":""}`)},
		{"缺arg", []byte(`{"id":"paper1","event":"subscribe"}`)},
		{"arg不是对象", []byte(`{"id":"paper1","event":"subscribe","arg":[{"channel":"candle1m","instId":"BTC-USDT"}]}`)},
		{"arg缺标的", []byte(`{"id":"paper1","event":"subscribe","arg":{"channel":"candle1m"}}`)},
		{"arg缺频道", []byte(`{"id":"paper1","event":"subscribe","arg":{"instId":"BTC-USDT"}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseLivePacket(tc.frame)
			fault := liveFaultOf(t, err)
			if fault.Reason != domain.ReasonUpstreamBadResponse || fault.Message == "" {
				t.Fatalf("frame %q: %v", tc.frame, err)
			}
		})
	}
	t.Run("经会话在首根前重试三次", func(t *testing.T) {
		srv, conns := liveStub(t, func(_ int32, conn *websocket.Conn) {
			for _, frame := range []string{ack, "not json"} {
				if err := liveWrite(conn, websocket.MessageText, frame); err != nil {
					return
				}
			}
			_, _, _ = conn.Read(context.Background())
		})
		c := newLiveClock(liveBase)
		results, ended := liveStart(t, LiveInput{URL: liveWS(srv)}, c)
		liveDrive(t, c, ended, liveByFrames(c))
		got := liveFinish(t, results)
		fault := liveFaultOf(t, got.err)
		if fault.Reason != domain.ReasonUpstreamBadResponse || !strings.Contains(fault.Message, "帧不是符合契约的 JSON") {
			t.Fatalf("stream: %+v, %v", got.stats, got.err)
		}
		liveWaitConns(t, conns, 3)
		if conns.Load() != 3 || got.stats.Attempts != 3 || got.stats.Accepted != 0 {
			t.Fatalf("conns=%d stats=%+v", conns.Load(), got.stats)
		}
	})
}

func TestLiveClockGoesBackward(t *testing.T) {
	var bars []domain.Candle
	session := liveSession{seen: map[int64]domain.Candle{}, accept: func(_ LiveFrame, bar domain.Candle, _ bool) error {
		bars = append(bars, bar)
		return nil
	}}
	apply := func(open, at int64) {
		t.Helper()
		m, _ := parseLivePacket([]byte(liveTestData(Instrument, liveTestRow(open, "1"))))
		rows, _ := parseLiveRows(m.data)
		if _, err := session.apply(context.Background(), nil, livePacket{at: time.UnixMilli(at)}, rows); err != nil {
			t.Fatal(err)
		}
	}
	apply(120_000, 280_123)
	apply(180_000, 250_000) // 墙钟回拨了半分钟
	if len(bars) != 2 || bars[1].ReceivedAtMS != 250_000 || bars[1].AvailableAtMS != 280_123 {
		t.Fatalf("回拨时可用时刻应保持 280123: %+v", bars)
	}
	// 两行落盘后交给数据集层严格复算也要能通过。
	capDir := filepath.Join(t.TempDir(), "capture")
	w, err := dataset.OpenCapture(outdir.OSFS{}, capDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bar := range bars {
		if err := w.Append(bar.ReceivedAtMS, []byte("{}"), bar, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Finish(dataset.CaptureInterrupted, "user_interrupted", 0, 0); err != nil {
		t.Fatal(err)
	}
	cap, err := dataset.LoadCapture(capDir)
	if err != nil || len(cap.Bars) != 2 || cap.Bars[1].AvailableAtMS != 280_123 {
		t.Fatalf("capture = %+v, %v", cap, err)
	}
}

// 首根后第 119 秒 999 毫秒来了新根：还没到 120 秒的停滞期限，接受并继续。
func TestLiveNewBarJustBeforeStall(t *testing.T) {
	p := newLivePump(t, true)
	const start = liveBase + 123
	c := newLiveClock(start)
	results, ended := liveStart(t, LiveInput{URL: p.url, MaxBars: 2}, c)
	sent, quiets := false, 0
	liveDrive(t, c, ended, func(tm observedLiveTimer) {
		switch {
		case tm.delay == handshake:
		case tm.delay == pongLimit:
		case !sent && tm.delay == quietLimit:
			p.send(liveTestData(Instrument, liveTestRow(120_000, "1")))
			sent = true
		case tm.delay == quietLimit && quiets < 5:
			quiets++
			c.fire(tm)
		case tm.delay == quietLimit:
			// 第 100 秒之后：不等到 120 秒，在第 119 秒 999 毫秒送上第二根。
			c.now.Add(19_999)
			p.send(liveTestData(Instrument, liveTestRow(180_000, "1")))
		default:
			c.fire(tm)
		}
	})
	got := liveFinish(t, results)
	if got.err != nil || got.stats.Accepted != 2 || len(got.bars) != 2 || got.bars[1].AvailableAtMS != start+119_999 {
		t.Fatalf("stream: %+v, %+v, %v", got.stats, got.bars, got.err)
	}
	if p.conns.Load() != 1 || got.stats.Attempts != 1 {
		t.Fatalf("conns=%d stats=%+v", p.conns.Load(), got.stats)
	}
}

func TestLiveSubscribedCallbackAndAttempts(t *testing.T) {
	const (
		otherID  = `{"id":"other","event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`
		business = `{"event":"error","msg":"bad op","code":"60012"}`
	)
	srv, conns := liveStub(t, func(n int32, conn *websocket.Conn) {
		frames := []string{ack}
		if n == 1 {
			// id 不符的确认、被接受的确认、重复的确认，然后一个业务错误（首根前，触发重连）。
			frames = []string{otherID, ack, ack, business}
		} else {
			frames = append(frames, liveTestData(Instrument, liveTestRow(120_000, "1")))
		}
		for _, frame := range frames {
			if err := liveWrite(conn, websocket.MessageText, frame); err != nil {
				return
			}
		}
		_, _, _ = conn.Read(context.Background())
	})
	c := newLiveClock(liveBase + 123)
	var subscribed atomic.Int32
	results, ended := liveStart(t, LiveInput{URL: liveWS(srv), MaxBars: 1, Subscribed: func() { subscribed.Add(1) }}, c)
	liveDrive(t, c, ended, liveByFrames(c))
	got := liveFinish(t, results)
	if got.err != nil || subscribed.Load() != 2 || got.stats.Attempts != 2 || conns.Load() != 2 || got.stats.Accepted != 1 {
		t.Fatalf("subscribed=%d conns=%d stats=%+v err=%v", subscribed.Load(), conns.Load(), got.stats, got.err)
	}
}

// liveDeadPipe 是握手之后那条连接的替身：读一直等到关闭，写必定失败。
type liveDeadPipe struct {
	closed chan struct{}
	once   sync.Once
	writes atomic.Int32
}

func (p *liveDeadPipe) Read([]byte) (int, error) {
	<-p.closed
	return 0, io.EOF
}

func (p *liveDeadPipe) Write([]byte) (int, error) {
	p.writes.Add(1)
	return 0, errors.New("注入的写入失败")
}

func (p *liveDeadPipe) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// liveDeadTransport 代替网络：握手回 101，正文是写必定失败的连接。
type liveDeadTransport struct {
	body *liveDeadPipe
	hits atomic.Int32
}

func (tr *liveDeadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.hits.Add(1)
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	h := http.Header{}
	h.Set("Connection", "Upgrade")
	h.Set("Upgrade", "websocket")
	h.Set("Sec-WebSocket-Accept", base64.StdEncoding.EncodeToString(sum[:]))
	return &http.Response{StatusCode: http.StatusSwitchingProtocols, Header: h, Body: tr.body}, nil
}

// TestLiveSubscribeWriteFailure：握手成功但订阅写不出去。每次尝试都以「发送订阅失败」结束，
// 首根前重试到 3 次，零根。
func TestLiveSubscribeWriteFailure(t *testing.T) {
	body := &liveDeadPipe{closed: make(chan struct{})}
	tr := &liveDeadTransport{body: body}
	c := newLiveClock(liveBase)
	results, ended := liveStart(t, LiveInput{
		URL: "wss://example.invalid/ws/v5/business", Client: &http.Client{Transport: tr},
	}, c)
	liveDrive(t, c, ended, liveByFrames(c))
	got := liveFinish(t, results)
	fault := liveFaultOf(t, got.err)
	if fault.Reason != domain.ReasonUpstreamNetwork || !strings.Contains(fault.Message, "发送订阅失败") {
		t.Fatalf("预期「发送订阅失败」的上游网络错误，实际 fault=%+v err=%v", fault, got.err)
	}
	if got.stats.Attempts != 3 || tr.hits.Load() != 3 || body.writes.Load() != 3 || len(got.bars) != 0 {
		t.Fatalf("预期 3 次尝试、3 次握手、3 次写入、零根，实际 stats=%+v 握手=%d 写入=%d 接受=%d",
			got.stats, tr.hits.Load(), body.writes.Load(), len(got.bars))
	}
}
