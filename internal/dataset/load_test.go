package dataset

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildDataset 在临时目录构造数据集：以嵌入样本为基准改写 bars.csv
// （可选）、重算指纹写回 dataset.json，再对元数据做可选变换。
// barsMutate 为 nil 时保留原样本；barsMutate 返回错误时中止构造。
func buildDataset(t *testing.T, barsMutate func(raw []byte) ([]byte, error), metaMutate func(m *Metadata)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ds")
	if err := CreateSample(dir); err != nil {
		t.Fatal(err)
	}
	if barsMutate != nil {
		raw, err := os.ReadFile(filepath.Join(dir, "bars.csv"))
		if err != nil {
			t.Fatal(err)
		}
		newRaw, err := barsMutate(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bars.csv"), newRaw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 重算指纹使数据集内容自洽，让错误来自被测的校验层而非指纹。
	raw, _ := os.ReadFile(filepath.Join(dir, "bars.csv"))
	metaRaw, _ := os.ReadFile(filepath.Join(dir, "dataset.json"))
	var m Metadata
	if err := json.Unmarshal(metaRaw, &m); err != nil {
		t.Fatal(err)
	}
	m.BarsSHA256 = SHA256Hex(raw)
	if metaMutate != nil {
		metaMutate(&m)
	}
	out, _ := json.MarshalIndent(m, "", "  ")
	out = append(out, '\n')
	if err := os.WriteFile(filepath.Join(dir, "dataset.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// dropBar 删除指定数据行（行号从 1 计，1 为首根）。
func dropBar(t *testing.T, raw []byte, idx int) []byte {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	data := append([]string{}, lines[1:]...)
	data = append(data[:idx], data[idx+1:]...)
	return []byte(strings.Join(append([]string{lines[0]}, data...), "\n") + "\n")
}

func TestLoadDenseGaps(t *testing.T) {
	// 首个缺口的时刻钉住整串：首段、中段、尾段与首尾并存各一例，覆盖首个缺口定位的全部分支。
	cases := []struct {
		desc string
		drop []int // 从大下标往小下标删
		want string
	}{
		{"缺首根", []int{0}, "bars.csv: dense 数据集缺 1 根，首个缺口 1735689600000（2025-01-01T00:00Z）"},
		{"缺中间根", []int{2}, "bars.csv: dense 数据集缺 1 根，首个缺口 1735689720000（2025-01-01T00:02Z）"},
		{"缺末根", []int{4}, "bars.csv: dense 数据集缺 1 根，首个缺口 1735689840000（2025-01-01T00:04Z）"},
		{"首根与末根都缺", []int{4, 0}, "bars.csv: dense 数据集缺 2 根，首个缺口 1735689600000（2025-01-01T00:00Z）"},
		{"中间缺两段", []int{3, 1}, "bars.csv: dense 数据集缺 2 根，首个缺口 1735689660000（2025-01-01T00:01Z）"},
	}
	for _, c := range cases {
		dir := buildDataset(t, func(raw []byte) ([]byte, error) {
			for _, i := range c.drop {
				raw = dropBar(t, raw, i)
			}
			return raw, nil
		}, nil)
		_, err := Load(dir)
		var ie *InputError
		if !errors.As(err, &ie) {
			t.Fatalf("%s: 应为 *InputError（退出 2），得到 %T: %v", c.desc, err, err)
		}
		if err.Error() != c.want {
			t.Errorf("%s: 错误不符:\n got %q\nwant %q", c.desc, err, c.want)
		}
	}
}

func TestLoadWindowViolations(t *testing.T) {
	// 窗口外行：在最前插入一根 open=1735689540000（升序保持，位于 from 之前）。
	dir := buildDataset(t, func(raw []byte) ([]byte, error) {
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		extra := "1735689540000,1735689600000,1735689600000,,100.00000000,100.00000000,100.00000000,100.00000000,10.00000000"
		return []byte(strings.Join(append([]string{lines[0], extra}, lines[1:]...), "\n") + "\n"), nil
	}, nil)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "之外") {
		t.Errorf("窗口外行应被拒: %v", err)
	}

	// historical-close 下 available 严格大于 close：应拒。
	dir = buildDataset(t, func(raw []byte) ([]byte, error) {
		return []byte(strings.Replace(string(raw),
			"1735689660000,1735689720000,1735689720000,",
			"1735689660000,1735689720000,1735689720500,", 1)), nil
	}, nil)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "historical-close") {
		t.Errorf("historical-close 须 available==close: %v", err)
	}

	// historical-close 下 received 非空：应拒（received 取不晚于 available 的合法值，
	// 使行级校验放行、由 time_mode 分支拦截）。
	dir = buildDataset(t, func(raw []byte) ([]byte, error) {
		return []byte(strings.Replace(string(raw),
			"1735689660000,1735689720000,1735689720000,,",
			"1735689660000,1735689720000,1735689720000,1735689719900,", 1)), nil
	}, nil)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "received_at_ms 须留空") {
		t.Errorf("historical-close 须 received 留空: %v", err)
	}
}

func TestLoadRecordedReceive(t *testing.T) {
	// recorded-receive：全部行 received 非空且不晚于 available → 合法；
	// received 缺失 → 拒。
	fillRecorded := func(raw []byte) ([]byte, error) {
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		for i := 1; i < len(lines); i++ {
			f := strings.Split(lines[i], ",")
			f[3] = f[2] // received = available（非空且不晚于 available）
			lines[i] = strings.Join(f, ",")
		}
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	}
	dir := buildDataset(t, fillRecorded, func(m *Metadata) { m.TimeMode = TimeModeRecorded })
	if _, err := Load(dir); err != nil {
		t.Fatalf("recorded-receive 合法形态被拒: %v", err)
	}
	dir = buildDataset(t, nil, func(m *Metadata) { m.TimeMode = TimeModeRecorded })
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "received_at_ms 须非空") {
		t.Errorf("recorded-receive 缺 received 应被拒: %v", err)
	}
}

func TestLoadTamper(t *testing.T) {
	// 1) 值篡改且破坏 OHLC 关系：行级校验拦截。
	dir := buildDataset(t, func(raw []byte) ([]byte, error) {
		return []byte(strings.Replace(string(raw), ",110.00000000,110.00000000,110.00000000,",
			",110.00000000,110.00000000,111.00000000,", 1)), nil
	}, nil)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "low") {
		t.Errorf("OHLC 破坏应被行级校验拦截: %v", err)
	}

	// 2) volume 改一位：行级校验放行，仅指纹能抓（buildDataset 已重算指纹，
	//    这里再把 dataset.json 的指纹改回黄金值制造不一致）。
	dir = buildDataset(t, func(raw []byte) ([]byte, error) {
		return []byte(strings.Replace(string(raw), ",10.00000000", ",10.00000001", 1)), nil
	}, func(m *Metadata) { m.BarsSHA256 = goldenSHA })
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "bars_sha256") {
		t.Errorf("volume 篡改应由指纹拦截: %v", err)
	}

	// 3) 等价文本变体（100.00000000 -> 100.0）：解析值不变，仅指纹能抓。
	dir = buildDataset(t, func(raw []byte) ([]byte, error) {
		return []byte(strings.Replace(string(raw), "110.00000000", "110.0", 1)), nil
	}, func(m *Metadata) { m.BarsSHA256 = goldenSHA })
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "bars_sha256") {
		t.Errorf("等价文本变体应由指纹拦截: %v", err)
	}

	// 4) 数据完好、dataset.json 指纹字段被篡（64 个 0）。
	dir = buildDataset(t, nil, func(m *Metadata) {
		m.BarsSHA256 = strings.Repeat("0", 64)
	})
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "bars_sha256") {
		t.Errorf("指纹字段篡改应被拒: %v", err)
	}
}

func TestLoadMetadataViolations(t *testing.T) {
	cases := []struct {
		desc string
		f    func(m *Metadata)
	}{
		{"schema_version 非 1", func(m *Metadata) { m.SchemaVersion = 2 }},
		{"source 非法", func(m *Metadata) { m.Source = "binance" }},
		{"bar_ms 非 60000", func(m *Metadata) { m.BarMS = 30000 }},
		{"row_count 不符", func(m *Metadata) { m.RowCount = 4 }},
		{"from_ms 不符", func(m *Metadata) { m.FromMS = 1735689600000 + 60000 }},
		{"to_ms 不符", func(m *Metadata) { m.ToMS = 1735689900000 + 60000 }},
		{"missing_count 与重算不符", func(m *Metadata) { m.MissingCount = 3 }},
		{"fixture duplicates_ignored 须 0", func(m *Metadata) { m.DuplicatesIgnored = 3 }},
		{"fixture unconfirmed_skipped 须 0", func(m *Metadata) { m.UnconfirmedSkipped = 1 }},
		{"fixture market 错", func(m *Metadata) { m.Market = "SPOT" }},
		{"计数负值", func(m *Metadata) { m.DuplicatesIgnored = -1 }},
	}
	for _, c := range cases {
		dir := buildDataset(t, nil, c.f)
		if _, err := Load(dir); err == nil {
			t.Errorf("%s: 意外通过", c.desc)
		}
	}
}

func TestLoadOKXRestMetadata(t *testing.T) {
	okxMetadata := func(m *Metadata) {
		m.Source = SourceOKXRest
		m.Market = "SPOT"
		m.DuplicatesIgnored = 1
		m.UnconfirmedSkipped = 2
	}
	if _, err := Load(buildDataset(t, nil, okxMetadata)); err != nil {
		t.Fatalf("合法 okx-rest 数据集应通过：%v", err)
	}

	for _, tc := range []struct {
		field, want string
		mutate      func(*Metadata)
	}{
		{"market", "SPOT", func(m *Metadata) { m.Market = "fixture-spot" }},
		{"instrument", "BTC-USDT", func(m *Metadata) { m.Instrument = "ETH-USDT" }},
		{"base_unit", "BTC", func(m *Metadata) { m.BaseUnit = "SHARE" }},
		{"quote_unit", "USDT", func(m *Metadata) { m.QuoteUnit = "SIM" }},
		{"time_mode", "historical-close", func(m *Metadata) { m.TimeMode = TimeModeRecorded }},
		{"gap_policy", "dense", func(m *Metadata) { m.GapPolicy = GapPolicySparse }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			dir := buildDataset(t, nil, func(m *Metadata) {
				okxMetadata(m)
				tc.mutate(m)
			})
			_, err := Load(dir)
			var input *InputError
			want := "dataset.json: " + tc.field + ": okx-rest 数据集须为 \"" + tc.want + "\""
			if !errors.As(err, &input) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("应由元数据校验拒绝错误的 %s，得到 %v", tc.field, err)
			}
		})
	}
}

func TestLoadVoyageMetadata(t *testing.T) {
	voyageMetadata := func(m *Metadata) {
		m.Source = SourceVoyageREST
		m.Market = "one-piece-dev"
		m.Instrument = "D14001F4649BOP"
		m.BaseUnit = "SHARE"
		m.QuoteUnit = "SIM"
		m.GapPolicy = GapPolicySparse
	}
	if _, err := Load(buildDataset(t, nil, voyageMetadata)); err != nil {
		t.Fatalf("合法 voyagefeed-rest 数据集应通过: %v", err)
	}
	for _, tc := range []struct {
		field  string
		mutate func(*Metadata)
	}{
		{"market", func(m *Metadata) { m.Market = "" }},
		{"instrument", func(m *Metadata) { m.Instrument = " " }},
		{"base_unit", func(m *Metadata) { m.BaseUnit = "BTC" }},
		{"quote_unit", func(m *Metadata) { m.QuoteUnit = "USDT" }},
		{"time_mode", func(m *Metadata) { m.TimeMode = TimeModeRecorded }},
		{"gap_policy", func(m *Metadata) { m.GapPolicy = GapPolicyDense }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			dir := buildDataset(t, nil, func(m *Metadata) {
				voyageMetadata(m)
				tc.mutate(m)
			})
			_, err := Load(dir)
			var input *InputError
			if !errors.As(err, &input) || !strings.HasPrefix(err.Error(), "dataset.json: "+tc.field+": voyagefeed-rest") {
				t.Errorf("应由元数据校验拒绝错误的 %s: %v", tc.field, err)
			}
		})
	}
}

func TestLoadMalformedMetadata(t *testing.T) {
	base := filepath.Join(t.TempDir(), "ds")
	if err := CreateSample(base); err != nil {
		t.Fatal(err)
	}
	rewrite := func(t *testing.T, content string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "ds")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		bars, _ := os.ReadFile(filepath.Join(base, "bars.csv"))
		os.WriteFile(filepath.Join(dir, "bars.csv"), bars, 0o644)
		os.WriteFile(filepath.Join(dir, "dataset.json"), []byte(content), 0o644)
		return dir
	}
	for _, c := range []struct{ desc, body string }{
		{"非 JSON", "not-json"},
		{"未知字段", `{"schema_version":1,"extra":1}`},
		{"尾随第二对象", `{"schema_version":1} {"schema_version":1}`},
		{"空对象", `{}`},
	} {
		if _, err := Load(rewrite(t, c.body)); err == nil {
			t.Errorf("%s: 意外通过", c.desc)
		}
	}
	// 缺文件。
	_, err := Load(filepath.Join(t.TempDir(), "empty"))
	if err == nil {
		t.Error("不存在的数据集应被拒")
	}
	var ie *InputError
	if !errors.As(err, &ie) {
		t.Errorf("路径不存在应归 2，得到 %T", err)
	}
	// bars.csv 单独缺失（dataset.json 存在）。
	dir := filepath.Join(t.TempDir(), "ds")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "dataset.json"), []byte(`{}`), 0o644)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "bars.csv") {
		t.Errorf("bars.csv 缺失应被拒: %v", err)
	}
	// --dataset 指向普通文件（ENOTDIR）。
	f := filepath.Join(t.TempDir(), "plainfile")
	os.WriteFile(f, []byte("x"), 0o644)
	_, err = Load(filepath.Join(f, "dataset.json"))
	if !errors.As(err, &ie) {
		t.Errorf("ENOTDIR 应归 2，得到 %T: %v", err, err)
	}
}
