package engine

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"example.com/quay/internal/domain"
	"example.com/quay/internal/strategy"
)

// 本文件是 S3 对引擎与策略的追加用例：溢出点名出错量、出错 K 线的定位、摘要的末根时刻、
// 策略的规范化参数。

// maxCash 是 8 位定点能表示的最大金额。
const maxCash = "92233720368.54775807"

// bigBar 生成一根开盘等于收盘的 K 线，价格由文本给出。
func bigBar(minute int, price string) domain.Candle {
	p := domain.MustFixed(price)
	return domain.Candle{
		OpenTimeMS: ms(minute), CloseTimeMS: ms(minute + 1), AvailableAtMS: ms(minute + 1),
		Open: p, High: p, Low: p, Close: p, Volume: fx("10"),
	}
}

// TestOverflowNamesQuantity 钉住六类可达溢出：消息点名出错的量、按 8 位小数写出越界的值，
// 原因码是 fixed_point_overflow，位置是出错 K 线的开盘毫秒，消息注明第几根。
func TestOverflowNamesQuantity(t *testing.T) {
	cases := []struct {
		desc string
		bars []domain.Candle
		cfg  *Config
		rows []domain.Signal
		// failBar 是出错 K 线的下标。
		failBar int
		want    string
	}{
		{"名义额", flat(3, "1000000"), sigCfg(func(c *Config) { c.MaxPosition = fx("2000000") }),
			[]domain.Signal{sig("t", "s", 1, "1000000")}, 2, "名义成交额 1010000000000.00000000 超出 8 位定点范围（约 922 亿）"},
		{"买价", flat(3, "92233720368"), sigCfg(),
			// 数量取最小下单量，但买价先溢出：开盘价乘 1.01 已超出定点范围。
			[]domain.Signal{sig("t", "s", 1, "0.00000001")}, 2, "买价 93156057571.68000000 超出 8 位定点范围（约 922 亿）"},
		{"买入所需现金", flat(3, "92233720368"), sigCfg(func(c *Config) { c.SlippageBPS = 0 }),
			// 名义额 92233720368 尚可表示，加上手续费后越界。
			[]domain.Signal{sig("t", "s", 1, "1")}, 2, "买入所需现金 93156057571.68000000 超出 8 位定点范围（约 922 亿）"},
		{"持仓市值", []domain.Candle{flatBar(0, "1"), flatBar(1, "1"), flatBar(2, "1"), bigBar(3, "92233720368")},
			sigCfg(func(c *Config) { c.SlippageBPS = 0; c.MaxPosition = fx("2") }),
			// 先以 1 的价格买入 2，再在收盘 92233720368 时估值。
			[]domain.Signal{sigAt("t", "s", ms(0), "2")}, 3, "持仓市值 184467440736.00000000 超出 8 位定点范围（约 922 亿）"},
		{"净值", []domain.Candle{bigBar(0, "120"), bigBar(1, "120"), bigBar(2, "120"), bigBar(3, "200")},
			sigCfg(func(c *Config) { c.InitialCash = fx(maxCash); c.FeeBPS = 10; c.SlippageBPS = 5 }),
			[]domain.Signal{sig("t", "s", 1, "0.01")}, 3, "净值 92233720369.34595747 超出 8 位定点范围（约 922 亿）"},
		{"卖出后现金", []domain.Candle{flatBar(0, "1"), flatBar(1, "1"), flatBar(2, "1"), bigBar(3, "92233720360")},
			sigCfg(func(c *Config) { c.SlippageBPS = 0; c.InitialCash = fx(maxCash) }),
			// 先以 1 的价格买入 1，再在开盘 92233720360 卖出，卖出后的现金越界。
			[]domain.Signal{sigAt("t", "s", ms(0), "1"), sig("t", "x", 2, "0")}, 3,
			"卖出后现金 183545103523.93775807 超出 8 位定点范围（约 922 亿）"},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			e, err := New(c.cfg, nil, denseWin(c.bars), c.rows)
			if err != nil {
				t.Fatal(err)
			}
			var runErr error
			for i, b := range c.bars {
				runErr = e.OnBar(b)
				if runErr != nil {
					if i != c.failBar {
						t.Fatalf("应在下标 %d 出错，实际在下标 %d: %v", c.failBar, i, runErr)
					}
					break
				}
			}
			var f *domain.Fault
			if !errors.As(runErr, &f) || f.Kind != domain.FaultInternal || f.Reason != domain.ReasonFixedPointOverflow {
				t.Fatalf("应为内部错误 fixed_point_overflow: %v", runErr)
			}
			wantMsg := c.want + "（第 " + itoa(int64(c.failBar+1)) + " 根，开盘 " + utcSecond(c.bars[c.failBar].OpenTimeMS) + "）"
			if f.Message != wantMsg {
				t.Fatalf("消息不符:\n got %q\nwant %q", f.Message, wantMsg)
			}
			if f.Location != itoa(c.bars[c.failBar].OpenTimeMS) {
				t.Fatalf("位置应为出错 K 线的开盘毫秒: %q", f.Location)
			}
			// stderr 的溢出指引由命令层给出；这里确认引擎的消息里没有英文原始整数。
			if strings.ContainsAny(f.Message, "e+") || strings.Contains(f.Message, "int64") {
				t.Fatalf("消息不应出现原始整数或类型名: %q", f.Message)
			}
		})
	}
}

func flatBar(minute int, price string) domain.Candle { return candleAt(minute, price) }

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func utcSecond(v int64) string { return time.UnixMilli(v).UTC().Format("2006-01-02T15:04:05Z") }

// 摘要带最后一根完整 K 线的开盘时刻；没有完整 K 线时为 0。
func TestSummaryLastBarOpenTime(t *testing.T) {
	bars := goldenBars()
	rows := []domain.Signal{sig("fixture", "buy-1", 1, "1"), sig("fixture", "sell-1", 3, "0")}
	res := mustRun(t, sigCfg(), nil, denseWin(bars), rows, bars)
	if res.Summary.LastBarOpenTimeMS != ms(4) {
		t.Fatalf("LastBarOpenTimeMS = %d, want %d", res.Summary.LastBarOpenTimeMS, ms(4))
	}
	e, _ := New(sigCfg(), nil, denseWin(bars), nil)
	if err := e.Finish(StopCompleted); err != nil {
		t.Fatal(err)
	}
	empty, err := e.Result()
	if err != nil || empty.Summary.LastBarOpenTimeMS != 0 || empty.Summary.FinalEquity != fx("1000") {
		t.Fatalf("零根时末根时刻应为 0、期末净值等于初始现金: %+v %v", empty.Summary, err)
	}
}

// 策略的规范化参数：键序固定、金额为 8 位小数，与用户原文的写法无关。
func TestSMAParamsAreCanonical(t *testing.T) {
	cfg := smaCfg()
	for _, raw := range []string{`{"period":2,"long_target_base":"0.01000000"}`, `{"long_target_base":"0.01","period":2}`} {
		s, err := strategy.New(strategy.SMAID, []byte(raw),
			strategy.Constraints{MaxPosition: cfg.MaxPosition, QtyStep: cfg.QtyStep, MinOrder: cfg.MinOrder}, "strategy")
		if err != nil {
			t.Fatal(err)
		}
		if got := string(s.Params()); got != `{"period":2,"long_target_base":"0.01000000"}` {
			t.Errorf("规范化参数不符: %s", got)
		}
		var v map[string]json.RawMessage
		if err := json.Unmarshal(s.Params(), &v); err != nil {
			t.Fatal(err)
		}
	}
}

// 引擎内部错误的原因码在构造处封闭：所有不变量错误都是 engine_invariant，细节在消息里。
func TestInternalFaultsShareOneReason(t *testing.T) {
	bars := flat(3, "100")
	_, err := New(nil, nil, denseWin(bars), nil)
	wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "缺少配置")
	e, _ := New(sigCfg(), nil, denseWin(bars), nil)
	if err := e.OnBar(bars[0]); err != nil {
		t.Fatal(err)
	}
	err = e.OnBar(bars[0])
	wantFault(t, err, domain.FaultInternal, domain.ReasonEngineInvariant, "早于上一根收盘")
	// 重叠 K 线的错误同样带上出错位置，尽管它经数据集校验后不可达。
	var f *domain.Fault
	if !errors.As(err, &f) || f.Location != itoa(ms(0)) || !strings.Contains(f.Message, "第 2 根") {
		t.Fatalf("出错位置不符: %+v", f)
	}
	// 失败态的错误不补位置。
	wantFault(t, e.Finish(StopCompleted), domain.FaultInternal, domain.ReasonEngineInvariant, "已出错")
	if errors.As(e.Finish(StopCompleted), &f) && f.Location != "" {
		t.Fatalf("失败态的错误不应带位置: %q", f.Location)
	}
}
