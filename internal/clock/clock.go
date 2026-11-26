// Package clock 是读取当前时刻与等待的唯一入口。
// 非测试代码不直接调用 time.Now 与 time.Sleep：它们只出现在 real.go 一个文件里，
// 其余代码拿到的都是注入的 Clock。离线测试用 Fake 记录睡眠、瞬间推进。
package clock

import "time"

// Clock 提供当前时刻与等待。时长一律由两次 Now 相减得到，不设 Since。
type Clock interface {
	Now() time.Time
	Sleep(d time.Duration)
}
