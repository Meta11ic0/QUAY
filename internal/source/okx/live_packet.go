package okx

import (
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"

	"example.com/quay/internal/domain"
)

type liveMessage struct {
	event, id, code, reason string
	matches                 bool
	data                    json.RawMessage
}

type liveRow struct {
	open  int64
	index int
	raw   json.RawMessage
}

func parseLivePacket(raw []byte) (liveMessage, error) {
	m := liveMessage{}
	if !utf8.Valid(raw) {
		return m, liveFault(domain.ReasonUpstreamBadResponse, "帧不是 UTF-8")
	}
	if err := domain.WalkStrict(raw, nil); err != nil {
		return m, liveFault(domain.ReasonUpstreamBadResponse, "帧不是符合契约的 JSON")
	}
	f, err := domain.Fields(raw)
	if err != nil {
		return m, liveFault(domain.ReasonUpstreamBadResponse, "帧顶层须为对象")
	}
	if f["event"] != nil {
		m.event, err = domain.DecodeString(f["event"])
		if err != nil || m.event == "" {
			return m, liveFault(domain.ReasonUpstreamBadResponse, "event 须为非空字符串")
		}
		if m.event == "error" || m.event == "notice" {
			m.code, _ = domain.DecodeString(f["code"])
			m.reason = domain.ReasonUpstreamBusiness
			if m.code == "50011" {
				m.reason = domain.ReasonUpstreamRateLimited
			}
			return m, nil
		}
		if m.event != "subscribe" {
			return m, nil
		}
		m.id, _ = domain.DecodeString(f["id"])
	}
	arg, err := domain.Fields(f["arg"])
	if err != nil {
		return m, liveFault(domain.ReasonUpstreamBadResponse, "arg 须为对象")
	}
	channel, ce := domain.DecodeString(arg["channel"])
	instrument, ie := domain.DecodeString(arg["instId"])
	if ce != nil || ie != nil {
		return m, liveFault(domain.ReasonUpstreamBadResponse, "arg 缺少频道或标的")
	}
	m.matches = channel == liveChannel && instrument == Instrument
	if m.event != "" || !m.matches {
		return m, nil
	}
	m.data = f["data"]
	return m, nil
}

func parseLiveRows(raw json.RawMessage) ([]liveRow, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil || list == nil {
		return nil, liveFault(domain.ReasonUpstreamBadResponse, "data 须为数组")
	}
	rows := make([]liveRow, 0, len(list))
	for i, raw := range list {
		var cols []json.RawMessage
		if err := json.Unmarshal(raw, &cols); err != nil || len(cols) == 0 {
			return nil, liveRowFault(domain.ReasonDataBadRow, fmt.Sprintf("frame row %d", i+1), "K 线缺少开盘时刻")
		}
		text, _ := domain.DecodeString(cols[0])
		open, err := domain.ParseMS("ts", text)
		if err != nil {
			return nil, liveRowFault(domain.ReasonDataBadRow, fmt.Sprintf("frame row %d", i+1), "开盘时刻无效")
		}
		rows = append(rows, liveRow{open: open, index: i, raw: raw})
	}
	slices.SortStableFunc(rows, func(a, b liveRow) int {
		if a.open < b.open {
			return -1
		}
		if a.open > b.open {
			return 1
		}
		return 0
	})
	return rows, nil
}
