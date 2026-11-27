package voyage

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"example.com/quay/internal/dataset"
	"example.com/quay/internal/domain"
)

const maxRows = 2000 // VoyageFeed 的单响应上限

const (
	fixedPerCent  = 1_000_000
	fixedPerShare = 100_000_000
)

func object(raw []byte) (map[string]json.RawMessage, error) {
	if err := domain.WalkStrict(raw, nil); err != nil {
		return nil, err
	}
	return domain.Fields(raw)
}

func parseStatus(fields map[string]json.RawMessage, market string) (time.Time, error) {
	actual, err := domain.DecodeString(fields["market_id"])
	if err != nil || actual != market {
		return time.Time{}, fmt.Errorf("status 的 market_id 与请求市场 %q 不一致", market)
	}
	stamp, err := parseTime(fields["event_time"])
	if err != nil {
		return time.Time{}, fmt.Errorf("status 的 event_time 无效: %w", err)
	}
	return stamp, nil
}

func parseBars(fields map[string]json.RawMessage) (string, []json.RawMessage, error) {
	seq, err := domain.DecodeString(fields["as_of_seq"])
	if err != nil {
		return "", nil, errors.New("bars 的 as_of_seq 须为非负十进制整数字符串")
	}
	if _, err := parseNatural(seq); err != nil {
		return "", nil, errors.New("bars 的 as_of_seq 须为非负十进制整数字符串")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(fields["items"], &items); err != nil || items == nil {
		return seq, nil, errors.New("bars 的 items 须为数组")
	}
	return seq, items, nil
}

func parseRow(raw []byte, fromMS, toMS int64, attempt int) (dataset.Row, bool, error) {
	fields, err := domain.Fields(raw)
	if err != nil {
		return dataset.Row{}, false, err
	}
	start, err := parseTime(fields["start_time"])
	if err != nil || start.UnixMilli()%domain.BarMs != 0 || start.Nanosecond() != 0 {
		return dataset.Row{}, false, errors.New("start_time 须为非负、对齐分钟的 RFC3339 时刻")
	}
	end, err := parseTime(fields["end_time"])
	if err != nil || !end.Equal(start.Add(time.Minute)) {
		return dataset.Row{}, false, errors.New("end_time 须比 start_time 晚一分钟")
	}
	openMS := start.UnixMilli()
	if openMS < fromMS || openMS >= toMS {
		return dataset.Row{}, false, nil
	}
	var complete bool
	if err := json.Unmarshal(fields["complete"], &complete); err != nil {
		return dataset.Row{}, false, errors.New("complete 须为布尔值")
	}
	row := dataset.Row{OpenMS: openMS, Confirmed: complete, Attempt: attempt}
	for _, f := range []struct {
		key   string
		to    *domain.Fixed
		scale int64
	}{
		{"open_cents", &row.Open, fixedPerCent},
		{"high_cents", &row.High, fixedPerCent},
		{"low_cents", &row.Low, fixedPerCent},
		{"close_cents", &row.Close, fixedPerCent},
		{"volume", &row.Volume, fixedPerShare},
	} {
		*f.to, err = parseScaled(fields[f.key], f.scale)
		if err != nil {
			return dataset.Row{}, false, fmt.Errorf("%s: %w", f.key, err)
		}
	}
	candle := domain.Candle{
		OpenTimeMS: openMS, CloseTimeMS: end.UnixMilli(), AvailableAtMS: end.UnixMilli(),
		Open: row.Open, High: row.High, Low: row.Low, Close: row.Close, Volume: row.Volume,
	}
	if err := candle.Validate(); err != nil {
		return dataset.Row{}, false, err
	}
	return row, true, nil
}

func parseTime(raw json.RawMessage) (time.Time, error) {
	text, err := domain.DecodeString(raw)
	if err != nil {
		return time.Time{}, err
	}
	stamp, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || stamp.UnixMilli() < 0 {
		return time.Time{}, errors.New("须为不早于 Unix 纪元的 RFC3339 时刻")
	}
	return stamp, nil
}

func parseScaled(raw json.RawMessage, scale int64) (domain.Fixed, error) {
	text, err := domain.DecodeString(raw)
	if err != nil {
		return 0, err
	}
	n, err := parseNatural(text)
	if err != nil {
		return 0, err
	}
	if n > math.MaxInt64/scale {
		return 0, errors.New("换算后超过 8 位定点整数的范围")
	}
	return domain.Fixed(n * scale), nil
}

func parseNatural(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("须为非负十进制整数字符串")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("须为非负十进制整数字符串")
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, errors.New("非负十进制整数超出 int64 范围")
	}
	return n, nil
}
