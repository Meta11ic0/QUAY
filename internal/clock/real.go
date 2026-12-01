package clock

import "time"

// real 是真实时钟。本文件是全模块唯一允许调用 time.Now 与 time.Sleep 的非测试文件，
// AST 守卫按「文件加选择子」豁免这里，其余位置一律禁止。
type real struct{}

// NewReal 返回真实时钟。只允许在 cmd/quay 的装配点调用（AST 守卫保证）：
// 其余包如果自己构造真实时钟，就绕过了注入，离线测试里会出现真实的等待。
func NewReal() Clock { return real{} }

// Now 原样返回 time.Now，保留单调读数。先经 UTC 或 Round 会去掉单调读数，
// 系统时钟回拨时节流等待就会变成回拨的时长。
func (real) Now() time.Time { return time.Now() }

// Sleep 真的等待 d。
func (real) Sleep(d time.Duration) { time.Sleep(d) }

// Timer 提供可停止的单次定时器，由长期连接注入以测试等待边界。
type Timer interface {
	Done() <-chan time.Time
	Stop() bool
}

type realTimer struct{ *time.Timer }

func (t realTimer) Done() <-chan time.Time { return t.C }

// NewTimer 启动使用单调时钟的定时器。
func NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }
