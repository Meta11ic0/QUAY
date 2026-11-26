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
