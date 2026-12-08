package okx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	"github.com/coder/websocket"
)

const ack = `{"id":"paper1","event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"}}`

func liveTestRow(open int64, confirm string) string {
	return fmt.Sprintf(`["%d","100","101","99","100","1","1","100","%s"]`, open, confirm)
}

func liveTestData(instrument string, rows ...string) string {
	return `{"arg":{"channel":"candle1m","instId":"` + instrument + `"},"data":[` + strings.Join(rows, ",") + "]}"
}

func liveServer(t *testing.T, messages ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer conn.CloseNow()
		kind, sub, err := conn.Read(r.Context())
		if err != nil || kind != websocket.MessageText || string(sub) != liveRequest {
			t.Errorf("subscribe = %s (%v)", sub, err)
			return
		}
		for _, msg := range messages {
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(msg)); err != nil {
				t.Errorf("write: %v", err)
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestLiveFinalBars(t *testing.T) {
	open := int64(120_000)
	first := liveTestRow(open, "1")
	second := liveTestRow(open+60_000, "1")
	third := liveTestRow(open+120_000, "1")
	frame := liveTestData(Instrument, third, second, liveTestRow(open+300_000, "1"))
	server := liveServer(t, liveTestData(Instrument, first), ack,
		liveTestData("ETH-USDT"), liveTestData(Instrument, liveTestRow(open, "0"), first),
		liveTestData(Instrument, first), frame)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var bars []domain.Candle
	var bodies []string
	at := time.UnixMilli(280_123)
	stats, err := StreamLive(ctx, LiveInput{
		URL: strings.Replace(server.URL, "http:", "ws:", 1), MaxBars: 3,
		Now: func() time.Time { return at }, Timer: clock.NewTimer,
	}, func(raw LiveFrame, bar domain.Candle, first bool) error {
		bars = append(bars, bar)
		if first {
			bodies = append(bodies, string(raw.Body))
		}
		return nil
	})
	if err != nil || stats != (LiveStats{Accepted: 3, Duplicates: 1, Unconfirmed: 1, BeforeAck: 1, OtherStream: 1, Attempts: 1}) {
		t.Fatalf("stream: %+v, %v", stats, err)
	}
	if len(bars) != 3 || bars[0].OpenTimeMS != open || bars[1].OpenTimeMS != open+60_000 ||
		bars[2].OpenTimeMS != open+120_000 || len(bodies) != 2 || bodies[1] != frame ||
		bars[0].AvailableAtMS != 280_123 || bars[2].AvailableAtMS != 300_000 ||
		bars[1].ReceivedAtMS != bars[2].ReceivedAtMS {
		t.Fatalf("bars=%+v bodies=%q", bars, bodies)
	}
}

func TestLiveStaleAndConflict(t *testing.T) {
	first := liveTestRow(120_000, "1")
	for _, tc := range []struct {
		name, next, reason string
		received           int64
		accepted           int
		ok                 bool // reason 为空：这一行应当被接受
	}{
		{"收盘后119999毫秒仍接受", first, "", 299_999, 0, true},
		{"收盘后120秒", first, domain.ReasonUpstreamTimeout, 300_000, 0, false},
		{"接收时刻为零", first, domain.ReasonDataBadRow, 0, 0, false},
		{"同键异值", strings.Replace(first, `"101"`, `"102"`, 1), domain.ReasonDataConflict, 299_999, 1, false},
		{"未知旧根", liveTestRow(60_000, "1"), domain.ReasonDataBadRow, 299_999, 1, false},
		{"缺分钟", liveTestRow(240_000, "1"), domain.ReasonUpstreamNetwork, 299_999, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.UnixMilli(tc.received)
			session := liveSession{seen: map[int64]domain.Candle{}, accept: func(LiveFrame, domain.Candle, bool) error { return nil }}
			if tc.accepted > 0 {
				m, _ := parseLivePacket([]byte(liveTestData(Instrument, first)))
				rows, _ := parseLiveRows(m.data)
				if _, err := session.apply(context.Background(), nil, livePacket{at: now}, rows); err != nil {
					t.Fatal(err)
				}
			}
			m, _ := parseLivePacket([]byte(liveTestData(Instrument, tc.next)))
			rows, _ := parseLiveRows(m.data)
			_, err := session.apply(context.Background(), nil, livePacket{at: now}, rows)
			if tc.ok {
				if err != nil || session.stats.Accepted != 1 || session.last.AvailableAtMS != tc.received {
					t.Fatalf("期限之内应接受: %+v, %v", session.stats, err)
				}
				return
			}
			var fault *domain.Fault
			if !errors.As(err, &fault) || fault.Reason != tc.reason || session.stats.Accepted != tc.accepted {
				t.Fatalf("stream: %+v, %v", session.stats, err)
			}
		})
	}
}

type observedLiveTimer struct {
	delay time.Duration
	ch    chan time.Time
}

func (t observedLiveTimer) Done() <-chan time.Time { return t.ch }
func (t observedLiveTimer) Stop() bool             { return true }

func TestLiveTextHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pong     bool
		stopText string
	}{
		{"文本pong不延长行情截止", true, "没有收到新收盘"},
		{"缺pong", false, "等待文本 pong 超时"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clock.NewFake(time.UnixMilli(180_123))
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			ping := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept: %v", err)
					return
				}
				defer conn.CloseNow()
				if _, _, err = conn.Read(ctx); err != nil {
					t.Errorf("subscribe: %v", err)
					return
				}
				for _, msg := range []string{ack, liveTestData(Instrument, liveTestRow(120_000, "1"))} {
					if err = conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
						t.Errorf("write: %v", err)
						return
					}
				}
				kind, body, err := conn.Read(ctx)
				if err != nil || kind != websocket.MessageText || string(body) != "ping" {
					ping <- fmt.Errorf("heartbeat = %d/%q/%v", kind, body, err)
					return
				}
				if tc.pong {
					err = conn.Write(ctx, websocket.MessageText, []byte("pong"))
				}
				ping <- err
				_, _, _ = conn.Read(ctx)
			}))
			defer server.Close()

			timers := make(chan observedLiveTimer, 32)
			next := func(want time.Duration) observedLiveTimer {
				t.Helper()
				for {
					select {
					case timer := <-timers:
						if timer.delay == want {
							return timer
						}
					case <-ctx.Done():
						t.Fatalf("未创建 %s 定时器", want)
					}
				}
			}
			accepted := make(chan struct{})
			type result struct {
				stats LiveStats
				err   error
			}
			done := make(chan result, 1)
			go func() {
				stats, err := StreamLive(ctx, LiveInput{
					URL: "ws" + strings.TrimPrefix(server.URL, "http"),
					Now: fake.Now,
					Timer: func(delay time.Duration) clock.Timer {
						timer := observedLiveTimer{delay, make(chan time.Time, 1)}
						timers <- timer
						return timer
					},
				}, func(LiveFrame, domain.Candle, bool) error { close(accepted); return nil })
				done <- result{stats, err}
			}()
			select {
			case <-accepted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			// 丢掉订阅确认阶段和首根之前已停掉的定时器。
			_ = next(handshake)
			_ = next(quietLimit)
			quiet := next(quietLimit)
			fake.Advance(quietLimit)
			quiet.ch <- fake.Now()
			pong := next(pongLimit)
			select {
			case err := <-ping:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.pong {
				quiet = next(quietLimit)
				fake.Advance(barLimit - quietLimit)
				quiet.ch <- fake.Now()
			} else {
				fake.Advance(pongLimit)
				pong.ch <- fake.Now()
			}
			got := <-done
			wantPongs := 0
			if tc.pong {
				wantPongs = 1
			}
			if got.err == nil || !strings.Contains(got.err.Error(), tc.stopText) || got.stats.Accepted != 1 || got.stats.Pongs != wantPongs {
				t.Fatalf("stats = %+v, err = %v", got.stats, got.err)
			}
		})
	}
}

func TestLiveRetriesBeforeAcceptance(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	var waits []time.Duration
	var holds = time.UnixMilli(180_123)
	stats, err := StreamLive(context.Background(), LiveInput{
		URL: "ws" + strings.TrimPrefix(srv.URL, "http"),
		Now: func() time.Time { return holds },
		Timer: func(delay time.Duration) clock.Timer {
			waits = append(waits, delay)
			ch := make(chan time.Time, 1)
			ch <- holds
			return observedLiveTimer{delay, ch}
		},
	}, func(LiveFrame, domain.Candle, bool) error { t.Fatal("unexpected bar"); return nil })
	if err == nil || stats.Accepted != 0 || requests.Load() != 3 || len(waits) != 2 ||
		waits[0] != time.Second || waits[1] != 2*time.Second {
		t.Fatalf("requests=%d waits=%v stats=%+v err=%v", requests.Load(), waits, stats, err)
	}
}

func TestLiveStopsBetweenRows(t *testing.T) {
	rows, err := parseLiveRows([]byte("[" + liveTestRow(120_000, "1") + "," + liveTestRow(180_000, "1") + "]"))
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []bool{true, false} {
		ctx, stop := context.WithCancel(context.Background())
		overflow := make(chan struct{})
		session := liveSession{
			in: LiveInput{MaxBars: 1}, seen: make(map[int64]domain.Candle),
			accept: func(LiveFrame, domain.Candle, bool) error {
				if user {
					stop()
				} else {
					close(overflow)
				}
				return nil
			},
		}
		_, err := session.apply(ctx, overflow, livePacket{at: time.UnixMilli(180_123)}, rows)
		stop()
		if err == nil || errors.Is(err, context.Canceled) != user || session.stats.Accepted != 1 {
			t.Fatalf("user=%v stats=%+v err=%v", user, session.stats, err)
		}
	}
}

func TestLiveFrameLimit(t *testing.T) {
	server := liveServer(t, ack, liveTestData(Instrument, liveTestRow(120_000, "1")), strings.Repeat("x", frameLimit+1))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stats, err := StreamLive(ctx, LiveInput{
		URL: "ws" + strings.TrimPrefix(server.URL, "http"),
		Now: func() time.Time { return time.UnixMilli(180_123) }, Timer: clock.NewTimer,
	}, func(LiveFrame, domain.Candle, bool) error { return nil })
	var fault *domain.Fault
	if !errors.As(err, &fault) || fault.Reason != domain.ReasonUpstreamBodyTooLarge || stats.Accepted != 1 {
		t.Fatalf("stream: %+v, %v", stats, err)
	}
}

func TestParseWSURL(t *testing.T) {
	for _, raw := range []string{"", "wss://ws.okx.com:8443/ws/v5/business"} {
		if _, err := ParseWSURL(raw); err != nil {
			t.Errorf("valid URL: %v", err)
		}
	}
	for _, raw := range []string{"wss:opaque", "ws://127.0.0.1", "wss://user:secret@example.com", "wss://example.com?secret", "wss://example.com#", "wss://example.com:0"} {
		if _, err := ParseWSURL(raw); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid URL accepted or echoed: %v", err)
		}
	}
}
