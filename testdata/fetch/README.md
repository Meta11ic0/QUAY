# `quay fetch` 文案验收索引

`failures.txt` 和 `usage.txt` 以 `=== 场景名` 分段，与对应的 Go 子用例同名或带「用法」前缀。`<out>` 等占位符由测试归一化。查找一条文案时，先按下表定位黄金段落或测试内的预期，再看同一子用例的结构断言。

| 用户看到的场景 | 用例编号及子用例 | 黄金文本 | 结构断言 |
| --- | --- | --- | --- |
| 必填参数、区间或时间格式有误 | K07 `TestFetchUsage`，如「缺少 --source」「范围超过 31 天」「时刻不对齐分钟」 | `usage.txt` 的「用法」段 | 退出 2，有 help 尾注，无 stdout，不建目录、不发请求 |
| API 基址不合法或包含应隐藏的值 | K07 `TestFetchUsage`，如「带用户信息」「路径里有 @」「协议段有两个非法 UTF-8 字节」 | `usage.txt` 的「用法」段 | 符合用法错误出口，敏感片段不回显 |
| 输出路径已占用、缺父目录或无创建权限 | K06 `TestFetchDirectoryErrors` | 测试内 `cases` 的预期字符串 | 退出 4，不发请求，已有文件保持原样 |
| 上游限流、重试或最终超时 | K03 `TestFetchFailureMatrix`，如「429 加 Retry-After 日期」「业务码 50011 耗尽」「502 三次后 503 读正文超时」 | `failures.txt` 对应段 | 核对退出码、原因、尝试次数、假时钟等待及证据完整性 |
| HTTP 状态、重定向、业务拒绝、连接或证书错误 | K03 `TestFetchFailureMatrix`，如「301 重定向」「403」「业务错误」「证书校验失败」 | `failures.txt` 对应段 | 核对状态类别、退出码、是否重试及证据指向 |
| 不合规响应、空页、游标停滞或预算超限 | K03 `TestFetchFailureMatrix`，如「JSON 层截断」「第 2 页为空」「502 后游标停滞」「尝试次数上限·第 200 次不是失败点」 | `failures.txt` 对应段 | 核对原因、尝试次数和已保存证据，验证上限后没有额外尝试 |
| 坏行、同键冲突或缺分钟 | K03 `TestFetchFailureMatrix`，如「坏行出现在重试之后」「同键冲突·跨页」「缺分钟·首段因未确认」「缺分钟·多段含首段和尾段」 | `failures.txt` 对应段 | 退出 2，核对位置、证据指向和失败原因，不发布数据集 |
| 建 raw 目录、存证、发布或失败详情写入出错 | K03 `TestFetchFailureMatrix`，如「raw 建不出来」「存证失败·写 meta」「写 dataset.json 失败且删 bars.csv 失败」「failure.json 写不出」 | `failures.txt` 对应段 | 核对失败位置和实际剩余文件，失败目录没有成功清单 |
| 内部错误 | K03 `TestFetchFailureMatrix` 的「内部错误」段，另见 `TestFetchInternalAfterPublish` | `failures.txt` 对应段 | 退出 4，保留已保存的证据，stdout 为空 |
| 下载完成与成功前曾重试 | K01 `TestFetchGoldenAnchor`、K02 `TestFetchSuccessShape`、E11 `TestFetchStdoutOneRetry` | 上述测试内的预期字符串 | 核对区间、根数、请求、重试计数和输出可读性 |
| 命令帮助 | K14 `TestFetchHelp`、K13 `TestFetchBinarySmoke` | `help.txt` | 退出 0，stderr 为空，帮助与真实二进制输出一致 |

K03 的 `fkcheck` 先按本例的注入数据和断言检查失败结构，再比对字面黄金。调整措辞时保留这些独立断言，并核对 stderr 首行与 `failure.json` 的 `message` 一致。上游文本净化另见 `TestFetchMessageClipAtExit`、`TestFetchProxyReasonSanitized`、`TestFetchProxyForgedWording` 和 `TestFetchCertErrorSanitized`。
