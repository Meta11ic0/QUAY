// Package domain 定义 Candle、Signal、Order、Fill、账户与金额等领域类型，
// 以及结构化错误（Fault 与 failure.json 的封闭原因码清单）、严格 JSON 校验与外来文本的净化。
// 它只依赖标准库，不读写文件，也不碰网络。
package domain
