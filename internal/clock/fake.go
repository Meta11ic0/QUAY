package clock

import (
	"sync"
	"time"
)

// Fake 是离线测试用的假时钟：Now 返回当前读数，Sleep 只推进读数并记下时长，不真的等待。
// HTTP 桩的处理函数在别的 goroutine 里读时钟，所以可以并发使用。
type Fake struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

// NewFake 返回读数为 start 的假时钟。
func NewFake(start time.Time) *Fake { return &Fake{now: start} }

// Now 返回当前读数。
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Sleep 把读数推进 d，并记下这次睡眠。
func (f *Fake) Sleep(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slept = append(f.slept, d)
	f.now = f.now.Add(d)
}

// Advance 把读数拨快 d，不记为睡眠（桩用它模拟处理一次请求的耗时）。
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// SetNow 把读数设成 t（桩用它模拟带小数的固定时刻）。
func (f *Fake) SetNow(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
}

// Slept 返回至今睡眠过的时长序列的副本。
func (f *Fake) Slept() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.slept...)
}
