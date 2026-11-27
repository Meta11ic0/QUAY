// Package okx 实现 OKX 行情接入：已结束区间的历史 1m K 线（REST）与收盘 K 线（WebSocket）。
// S4 只做历史 REST。history.go、page.go、judge.go 是不碰网络的纯函数——基址校验、请求构造、
// 页解析、判定；client.go 是下载循环，只通过注入的 HTTP 客户端、时钟与证据记录器碰外部世界。
package okx

import (
	"time"
)

// Limits 是一次下载的全部限制与节拍参数。生产用 DefaultLimits，离线测试注入小的值；
// 每个值都是恰等允许、多一拒绝。
type Limits struct {
	// RequestTimeout 是每次尝试的总预算，覆盖 DNS、连接、握手、响应头与正文。
	// RequestTimeout 是每次尝试的总预算，须大于 0（为 0 时每次尝试立即超时）。
	RequestTimeout time.Duration
	// MaxBodyBytes 是单个响应的上限。
	MaxBodyBytes int64
	// MaxTotalBytes 是一次下载里读到的正文累计上限，含被重试的尝试。
	MaxTotalBytes int64
	// MaxAttempts 是一次下载里最多发出的尝试次数，含重试。
	MaxAttempts int
	// MaxRange 是单次下载的最长时间范围。
	MaxRange time.Duration
	// MinInterval 是相邻两次尝试的开始时刻至少相隔的时间，含重试。
	MinInterval time.Duration
	// MaxRetries 是每个请求至多重试的次数（共至多 MaxRetries+1 次尝试）。
	MaxRetries int
	// Backoff 是第 n 次重试前的退避，下标从 0 起。
	Backoff []time.Duration
	// MaxRetryAfter 是 Retry-After 的采用上限，超过它就不重试。
	MaxRetryAfter time.Duration
	// PageLimit 是请求的 limit，也是单页行数的上限。
	PageLimit int
}

// DefaultLimits 给出生产默认值，对应设计书 7.1 的四个常数与四节的等待参数。
func DefaultLimits() Limits {
	return Limits{
		RequestTimeout: 10 * time.Second,
		MaxBodyBytes:   8 << 20,
		MaxTotalBytes:  100 << 20,
		MaxAttempts:    200,
		MaxRange:       31 * 24 * time.Hour,
		MinInterval:    250 * time.Millisecond,
		MaxRetries:     3,
		Backoff:        []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
		MaxRetryAfter:  60 * time.Second,
		PageLimit:      300,
	}
}

// WindowOK 报告 [fromMS, toMS) 是否落在 MaxRange 之内（含恰等于上限）。
func (l Limits) WindowOK(fromMS, toMS int64) bool {
	return toMS-fromMS <= l.MaxRange.Milliseconds()
}
