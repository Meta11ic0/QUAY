package domain

import "fmt"

// BarMs 是一分钟 K 线的周期毫秒数。
const BarMs int64 = 60_000

// Candle 是一根已确认的一分钟 K 线。
// 时间戳均为 Unix 毫秒；ReceivedAtMS 为 0 表示未记录
// （历史与样本数据集的 received_at_ms 留空）。
type Candle struct {
	OpenTimeMS    int64
	CloseTimeMS   int64
	AvailableAtMS int64
	ReceivedAtMS  int64
	Open, High    Fixed
	Low, Close    Fixed
	Volume        Fixed
}

// Validate 按设计书 3.1 校验单根 K 线的硬性条款。
// time_mode 相关的分支校验（historical-close 等值、received 绑定）
// 依赖数据集上下文，由 dataset.Load 承担。
func (c Candle) Validate() error {
	if c.OpenTimeMS < 0 {
		return fmt.Errorf("open_time_ms %d 为负", c.OpenTimeMS)
	}
	if c.CloseTimeMS < 0 {
		return fmt.Errorf("close_time_ms %d 为负（open_time_ms+60000 溢出回绕）", c.CloseTimeMS)
	}
	if c.CloseTimeMS != c.OpenTimeMS+BarMs {
		return fmt.Errorf("close_time_ms %d 不等于 open_time_ms+60000（%d）", c.CloseTimeMS, c.OpenTimeMS+BarMs)
	}
	if c.OpenTimeMS%BarMs != 0 {
		return fmt.Errorf("open_time_ms %d 未对齐 UTC 分钟", c.OpenTimeMS)
	}
	if c.AvailableAtMS < c.CloseTimeMS {
		return fmt.Errorf("available_at_ms %d 早于 close_time_ms %d", c.AvailableAtMS, c.CloseTimeMS)
	}
	if c.ReceivedAtMS != 0 && c.AvailableAtMS < c.ReceivedAtMS {
		return fmt.Errorf("available_at_ms %d 早于 received_at_ms %d", c.AvailableAtMS, c.ReceivedAtMS)
	}
	if c.Open <= 0 || c.High <= 0 || c.Low <= 0 || c.Close <= 0 {
		return fmt.Errorf("价格须为正数（open=%s high=%s low=%s close=%s）", c.Open, c.High, c.Low, c.Close)
	}
	if c.Volume < 0 {
		return fmt.Errorf("volume %s 为负", c.Volume)
	}
	if c.High < c.Open || c.High < c.Close {
		return fmt.Errorf("high %s 低于 open/close（%s/%s）", c.High, c.Open, c.Close)
	}
	if c.Low > c.Open || c.Low > c.Close {
		return fmt.Errorf("low %s 高于 open/close（%s/%s）", c.Low, c.Open, c.Close)
	}
	// 冗余于上两条，保留用于更精准的错误定位。
	if c.High < c.Low {
		return fmt.Errorf("high %s 低于 low %s", c.High, c.Low)
	}
	return nil
}
