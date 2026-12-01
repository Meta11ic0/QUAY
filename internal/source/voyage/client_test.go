package voyage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/domain"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/wire"
)

const market = "one-piece-dev"
const instrument = "D14001F4649BOP"
const prefix = "/v1/markets/" + market

func testTime(day, hour, minute int) int64 {
	return time.Date(2025, 1, day, hour, minute, 0, 0, time.UTC).UnixMilli()
}

func statusAt(eventTime string) string {
	return fmt.Sprintf(`{"market_id":%q,"event_time":%q,"server_time":"2026-01-01T00:00:00Z","state":"paused"}`, market, eventTime)
}

func rowAt(openMS int64, complete bool, volume string) string {
	return fmt.Sprintf(`{"start_time":%q,"end_time":%q,"open_cents":"12345","high_cents":"12380","low_cents":"12340","close_cents":"12363","volume":%q,"complete":%t}`,
		when(openMS), when(openMS+domain.BarMs), volume, complete)
}

func pageAt(seq string, items ...string) string {
	return fmt.Sprintf(`{"as_of_seq":%q,"items":[%s]}`, seq, strings.Join(items, ","))
}

func rig(t *testing.T, handler http.HandlerFunc) Input {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	base, err := ParseBaseURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := os.Mkdir(filepath.Join(out, "raw"), 0o700); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Unix(0, 0))
	return Input{
		Base: base, Market: market, Instrument: instrument,
		Client: wire.NewClient(nil, maxRequest), Clock: clk,
		Evidence: wire.NewRecorder(outdir.OSFS{}, out, clk), OutDir: out,
	}
}

func readMeta(t *testing.T, in Input, sequence int) wire.Meta {
	t.Helper()
	metaRaw, err := os.ReadFile(filepath.Join(in.OutDir, "raw", wire.MetaName(sequence)))
	if err != nil {
		t.Fatal(err)
	}
	var meta wire.Meta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(in.OutDir, "raw", wire.BodyName(sequence)))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Sequence != sequence || meta.BodyBytes != int64(len(body)) || meta.BodySHA256 != wire.BodySHA(body) {
		t.Fatalf("第 %d 份存证不符: %+v，实际正文 %d 字节", sequence, meta, len(body))
	}
	return meta
}

func TestLastUsesSimulatedClockAndFixedUnits(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	from := testTime(1, 4, 2)
	to := testTime(1, 4, 5)
	in := rig(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case prefix + "/status":
			fmt.Fprint(w, statusAt("2025-01-01T04:05:17Z"))
		case prefix + "/bars":
			q := r.URL.Query()
			if q.Get("from") != "2025-01-01T04:02:00Z" || q.Get("to") != "2025-01-01T04:05:00Z" ||
				q.Get("symbol") != instrument || q.Get("interval") != "1m" {
				t.Errorf("bars 查询参数不符: %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, pageAt("1234567890123456789", rowAt(to-domain.BarMs, false, "2"), rowAt(from+domain.BarMs, true, "5"), rowAt(from, true, "7")))
		default:
			t.Errorf("未预期的路径 %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	in.LastMinutes = 3
	got, fault := Download(in)
	if fault != nil {
		t.Fatal(fault)
	}
	mu.Lock()
	defer mu.Unlock()
	if got.FromMS != from || got.ToMS != to || got.Attempts != 2 || got.Stats.UnconfirmedSkipped != 1 ||
		len(got.Bars) != 2 || !reflect.DeepEqual(hits, []string{prefix + "/status", prefix + "/bars"}) {
		t.Fatalf("模拟时钟或区间结果不符: %+v 请求 %v", got, hits)
	}
	c := got.Bars[0]
	if c.OpenTimeMS != from || c.CloseTimeMS != from+domain.BarMs || c.AvailableAtMS != c.CloseTimeMS ||
		c.ReceivedAtMS != 0 || c.Open.String() != "123.45000000" || c.High.String() != "123.80000000" ||
		c.Low.String() != "123.40000000" || c.Close.String() != "123.63000000" || c.Volume.String() != "7.00000000" {
		t.Fatalf("时钟或分、股单位换算不符: %+v", c)
	}
	if readMeta(t, in, 1).AsOfSeq != "" || readMeta(t, in, 2).AsOfSeq != "1234567890123456789" {
		t.Fatal("未按响应类型存下精确 as_of_seq")
	}
}

func TestSegmentsOwnHalfOpenBoundaries(t *testing.T) {
	from := testTime(1, 0, 0)
	to := testTime(3, 0, 1)
	firstBoundary := testTime(2, 0, 0)
	lastBoundary := testTime(3, 0, 0)
	var mu sync.Mutex
	var requests [][2]string
	in := rig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix+"/status" {
			fmt.Fprint(w, statusAt("2025-01-03T00:01:09Z"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		requests = append(requests, [2]string{q.Get("from"), q.Get("to")})
		switch len(requests) {
		case 1:
			// 左段越界的不同版本和未确认条不得污染计数或阻塞右段。
			fmt.Fprint(w, pageAt("11", rowAt(firstBoundary, true, "98"), rowAt(firstBoundary, false, "97"),
				rowAt(from, true, "5"), rowAt(from, true, "05")))
		case 2:
			fmt.Fprint(w, pageAt("12"))
		case 3:
			fmt.Fprint(w, pageAt("13", rowAt(lastBoundary, true, "6"), rowAt(firstBoundary, true, "99")))
		}
	})
	in.FromMS, in.ToMS = from, to
	got, fault := Download(in)
	if fault != nil {
		t.Fatal(fault)
	}
	mu.Lock()
	defer mu.Unlock()
	want := [][2]string{{when(from), when(firstBoundary)}, {when(firstBoundary), when(lastBoundary)}, {when(lastBoundary), when(to)}}
	if !reflect.DeepEqual(requests, want) || got.Attempts != 4 || got.Stats.DuplicatesIgnored != 1 ||
		got.Stats.UnconfirmedSkipped != 0 || len(got.Bars) != 2 || got.Bars[1].OpenTimeMS != lastBoundary {
		t.Fatalf("分段、段外行为或去重不符: %+v 请求 %v", got, requests)
	}
	for i, seq := range []string{"11", "12", "13"} {
		if got := readMeta(t, in, i+2).AsOfSeq; got != seq {
			t.Errorf("第 %d 段 as_of_seq = %q, want %q", i+1, got, seq)
		}
	}
}

func TestDownloadFaultsKeepEvidence(t *testing.T) {
	from := testTime(1, 4, 1)
	to := testTime(1, 4, 5)
	row := rowAt(from, true, "7")
	cases := []struct {
		name, status, body, reason, location, seq string
		to                                        int64
		code, attempts                            int
	}{
		{name: "结束晚于模拟时钟", to: to + domain.BarMs, reason: domain.ReasonDataWindow, location: "request 1", code: 2, attempts: 1},
		{name: "status 市场不一致", status: `{"market_id":"other","event_time":"2025-01-01T04:05:17Z"}`, to: to, reason: domain.ReasonUpstreamBadResponse, location: "request 1", code: 3, attempts: 1},
		{name: "全部未确认", to: to, body: pageAt("7", rowAt(from, false, "7")), reason: domain.ReasonDataGap, location: strconv.FormatInt(from, 10), seq: "7", code: 2, attempts: 2},
		{name: "段内同键冲突", to: to, body: pageAt("8", row, rowAt(from, true, "9")), reason: domain.ReasonDataConflict, location: strconv.FormatInt(from, 10), seq: "8", code: 2, attempts: 2},
		{name: "整数股换算溢出", to: to, body: pageAt("9", rowAt(from, true, "92233720369")), reason: domain.ReasonDataBadRow, location: "request 2 row 1", seq: "9", code: 2, attempts: 2},
		{name: "非法单位类型", to: to, body: pageAt("9", strings.Replace(row, `"volume":"7"`, `"volume":7`, 1)), reason: domain.ReasonDataBadRow, location: "request 2 row 1", seq: "9", code: 2, attempts: 2},
		{name: "确认字段为 null", to: to, body: pageAt("9", strings.Replace(row, `"complete":true`, `"complete":null`, 1)), reason: domain.ReasonUpstreamBadResponse, location: "request 2", code: 3, attempts: 2},
		{name: "非法时间戳", to: to, body: pageAt("9", strings.Replace(row, when(from), "2025-01-01T04:01:00.0001Z", 1)), reason: domain.ReasonDataBadRow, location: "request 2 row 1", seq: "9", code: 2, attempts: 2},
		{name: "缺少 as_of_seq", to: to, body: `{"items":[]}`, reason: domain.ReasonUpstreamBadResponse, location: "request 2", code: 3, attempts: 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := rig(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == prefix+"/status" {
					if c.status != "" {
						fmt.Fprint(w, c.status)
						return
					}
					fmt.Fprint(w, statusAt("2025-01-01T04:05:17Z"))
					return
				}
				fmt.Fprint(w, c.body)
			})
			in.FromMS, in.ToMS = from, c.to
			got, fault := Download(in)
			if fault == nil || fault.Reason != c.reason || fault.Location != c.location || fault.ExitCode() != c.code ||
				got.Attempts != c.attempts || got.FromMS != from || got.ToMS != c.to {
				t.Fatalf("预期失败 %s/%s/退 %d，得到 %+v、%+v", c.reason, c.location, c.code, got, fault)
			}
			if !strings.Contains(fault.Message, "VoyageFeed") || !strings.Contains(fault.Message, "原") {
				t.Fatalf("缺少来源或证据指引: %s", fault.Message)
			}
			if meta := readMeta(t, in, c.attempts); !meta.BodyComplete || meta.AsOfSeq != c.seq {
				t.Fatalf("存证信息不符: %+v", meta)
			}
		})
	}
}
