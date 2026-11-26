package clock

import (
	"testing"
	"time"
)

var base = time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)

// 假时钟：Sleep 只推进读数并记录；Advance 与 SetNow 不记为睡眠；Slept 返回副本。
func TestFake(t *testing.T) {
	f := NewFake(base)
	if !f.Now().Equal(base) || len(f.Slept()) != 0 {
		t.Fatalf("初始读数不符: %v %v", f.Now(), f.Slept())
	}
	f.Sleep(time.Second)
	f.Advance(250 * time.Millisecond)
	f.SetNow(base.Add(3 * time.Second))
	f.Sleep(2 * time.Second)
	if got, want := f.Slept(), []time.Duration{time.Second, 2 * time.Second}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("睡眠记录应为 %v，得到 %v", want, got)
	}
	if !f.Now().Equal(base.Add(5 * time.Second)) {
		t.Errorf("读数应为 5 秒，得到 %v", f.Now().Sub(base))
	}
	slept := f.Slept()
	slept[0] = time.Hour
	if f.Slept()[0] != time.Second {
		t.Errorf("Slept 应返回副本")
	}
}

// 真实时钟的两个方法都可用；Now 自带单调读数（相减得到的是经过的时间）。
func TestReal(t *testing.T) {
	c := NewReal()
	a := c.Now()
	if a.IsZero() {
		t.Fatal("Now 不应返回零值")
	}
	c.Sleep(2 * time.Millisecond)
	if b := c.Now(); b.Sub(a) < 0 {
		t.Errorf("两次 Now 相减不应为负: %v", b.Sub(a))
	}
}
