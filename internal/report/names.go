package report

import "example.com/quay/internal/outdir"

// File 是一个待写出的输出文件，与 outdir.File 是同一个类型：报告只负责渲染内容，
// 写出由 outdir 负责。
type File = outdir.File

// 输出目录里的文件名。成功与失败运行的目录都是 7 个条目，按名集区分：
// 成功有 report.html、没有 failure.json，失败相反。
var (
	// SuccessFiles 是成功运行的七个文件，按发布顺序。
	SuccessFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "report.html", "summary.json"}
	// FailureFiles 是失败运行的七个文件，按发布顺序。
	FailureFiles = []string{"run.json", "signals.csv", "orders.csv", "fills.csv", "equity.csv", "failure.json", "summary.json"}
	// LedgerFiles 是四个账本 CSV，顺序固定。
	LedgerFiles = []string{"signals.csv", "orders.csv", "fills.csv", "equity.csv"}

	// SummaryName 是收尾标记：它存在即目录已收尾，status 说明是成功还是失败。
	SummaryName = "summary.json"
)
