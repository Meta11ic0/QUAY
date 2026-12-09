# 行情策略与回测系统设计书 v0.1

这个工具叫 `quay`（码头），坐在 VoyageFeed 的下游。VoyageFeed 持续产生价格，quay 拉取或接收价格，把策略规则转成买卖意向，在模拟账户里计算成交、手续费和持仓，再输出能核对每笔交易的报告。换成 OKX 真实行情之后，策略和账户的代码继续使用同一套接口。

这份设计面向本地研究和模拟交易。首版接 OKX 的 BTC-USDT 现货、VoyageFeed 的一个模拟标的，以及内置的五根一分钟 K 线。输入策略时选已注册的策略并填写参数。手上若已有别处生成的交易信号，则导入文件单独回放。执行器只操作模拟账户。

实现时从[第 9 节](#9-实施顺序与验收)逐关推进，接口、默认值和异常规则以正文为准。阅读行情链路可先看[交易系统与行情系统入门](trading-systems-learning-guide.md)，进一步理解语言、消息队列和网卡的用途见[从接收行情到策略回测](market-strategy-technology-guide.md)。

## 1. 一次运行要得到什么

假设有一根 BTC-USDT K 线，从 00:00 到 00:01。策略收到它的收盘价，决定把持仓提高到 0.01 BTC。系统记录这个信号何时可用，用其后有资格的开盘价估算成交，扣除费用，记下新的现金和持仓。历史模式从文件读这根 K 线，实时模式从 WebSocket 收到它，两者共用会计和成交规则。

| 入口 | 输入 | 输出 |
| --- | --- | --- |
| 历史回测 | 已确认 K 线、策略名和参数 | 信号、模拟订单、成交、净值和运行摘要 |
| 外部信号回测 | 已确认 K 线、CSV 信号文件 | 源信号到目标仓位的处理结果及同一套报告 |
| 实时模拟 | OKX 实时已确认 K 线、已注册策略 | 逐根保存的实际输入、可重放会话、模拟成交和报告 |
| VoyageFeed 对照 | 指定模拟标的的一分钟 K 线 | 同一引擎产生的报告，明确标识模拟来源 |

**交付通过条件**是离线样本逐项算对，重复运行输出一致。OKX 历史拉取有分页、错误和缺口测试。实时模拟实际接收收盘数据后能产生可回放记录。VoyageFeed 对照至少运行一次。没有网络时，联网关保留未验收状态，离线关和本地协议桩各自记录结果。

## 2. 进程、目录和技术选择

首版交付一个 Go 命令 `quay`，按需要拉历史、跑回测或打开实时会话。行情接入、策略、模拟执行和报告都在同一进程里。策略状态只由引擎循环更新。实时读连接可以用 goroutine，解析后交给容量 64 的有界队列。满了先停止该次会话并保留记录，避免无声丢掉行情。

~~~mermaid
flowchart LR
    A["历史下载或 VoyageFeed REST"] --> F["规范化数据集"]
    F --> R["按可用时刻回放"]
    W["OKX candle1m"] --> C["记录收到的收盘 K 线"]
    C --> R
    C --> E["按顺序处理行情"]
    R --> E
    J["内置策略配置"] --> E
    X["外部目标仓位 CSV"] --> E
    E --> S["模拟成交与账户"]
    S --> Q["逐笔明细、净值与 HTML 报告"]
~~~

| 位置 | 首版技术 | 选用依据 |
| --- | --- | --- |
| 运行及网络 | Go 1.25 及以上（本机已安装 Go 1.25.14 可直接使用；更高稳定版如 1.27.4 同样适用），标准库 `net/http`、`context` 和 `log/slog` | Go 在 2026 年 Stack Overflow 问卷中有可观采用，Coinbase 也公开过 Go 行情分发实践。现有 VoyageFeed 已用 Go，用户可对照熟悉同一套工具，首版仅用标准库与 `coder/websocket`，不强依赖 1.27 新增特性。 [Go 发布记录](https://go.dev/doc/devel/release) · [Stack Overflow 2026 技术问卷](https://survey.stackoverflow.co/2026/technology/data) · [Coinbase 行情工程](https://www.coinbase.com/blog/optimizing-producer-consumer-architecture-for-market-data-at-coinbase) |
| WebSocket | `github.com/coder/websocket@v1.8.15` | 库提供带 `context` 的读写接口，用取消和截止时间管理连接。公开发布页可核对版本，公司电脑 Ubuntu WSL 上的 VoyageFeed 已使用同一版本。 [发布记录](https://github.com/coder/websocket/releases/tag/v1.8.15) · [VoyageFeed 来源登记](../sources/source-index.md#2026-11-23策略回测设计的行情接口核对) |
| 数据和报告 | Go 标准库 `encoding/csv`、`encoding/json`、`crypto/sha256`、`html/template` | CSV 便于检查逐根行情和净值，JSON 方便传结构化配置并保存运行摘要。SHA-256 是内容指纹，用来核对文件是否被换过。HTML 模板可让浏览器直接打开报告，首版图形用页面内 SVG。 [Go 标准库](https://pkg.go.dev/std) |
| 金额与时间 | `math/big.Int`、`time` | 用 8 位定点和整数中间值核对舍入。原始时间统一转 Unix 毫秒，回放从输入取得时钟。 [大整数库](https://pkg.go.dev/math/big) · [时间库](https://pkg.go.dev/time) |
| 离线验证 | `testing`、`net/http/httptest`，Linux 或 WSL 下跑 `go test -race` | 标准库的本地测试服务器可模拟限流、乱序和断线，无须依赖真实交易所。竞争检测用来找并发访问冲突。 [HTTP 测试工具](https://pkg.go.dev/net/http/httptest) · [Go 竞争检测](https://go.dev/doc/articles/race_detector) |

2026 年 Stack Overflow 问卷的通用开发者样本中，Python 为 58.0%、Java 为 27.6%、C++ 为 24.3%、Rust 为 18.0%、Go 为 16.5%。问卷允许多选，比例用来找值得比较的候选，金融岗位和系统份额需要另找证据。首版选 Go 是因为要处理 HTTP、WebSocket 和文件，可沿用 VoyageFeed 已有的网络库，也便于只部署一个程序。研究常用的 Python、低延迟路径常见的 C++ 和 Rust、企业 Java 生态都有对应入口，进一步对照见[技术指南](market-strategy-technology-guide.md#5-同一个小时的回放几种语言怎么写)。 [Stack Overflow 2026 技术问卷](https://survey.stackoverflow.co/2026/technology/data)

本地样本优先用 CSV 和静态 SVG。PostgreSQL 适合多个进程共享任务和数据，Parquet 配 DuckDB 适合按列扫描大量历史，Lightweight Charts 适合需要交互缩放的价格图。首版先用读文件就能核验的输出。当多个独立进程需要各自保存消费位置和重放事件时，再评估 Kafka。 [DuckDB 读取 Parquet](https://duckdb.org/docs/stable/data/parquet/overview) · [Lightweight Charts](https://tradingview.github.io/lightweight-charts/) · [Kafka 基本概念](https://kafka.apache.org/documentation/#intro_concepts)

在独立目录 `/home/zxz/personal/quay` 实现，其他机器可使用任意本地路径。VoyageFeed 继续由原仓库启动和管理。

~~~text
cmd/quay/       命令解析、退出码与生命周期
internal/domain/        Candle、Signal、Order、Fill、账户和金额
internal/dataset/       bars.csv、元数据、校验、内容指纹
internal/source/okx/    REST 历史与 WebSocket 收盘 K 线
internal/source/voyage/ REST 模拟行情
internal/strategy/      注册表、参数校验、SMA 测试策略
internal/engine/        唯一处理循环、时间规则、执行模型
internal/report/        运行记录、CSV、HTML 模板
testdata/golden/        第 8 节的输入与预期值
README.md               安装、测试、运行和各类失败的处理步骤
~~~

## 3. 数据文件与输入检查

### 3.1 K 线从什么时候可用

一分钟 K 线是从开盘到收盘的一组统计。`open_time_ms` 是周期起点，`close_time_ms` 是下一分钟起点，该周期覆盖前闭后开的时间区间。`available_at_ms` 是本次运行可以开始使用这根收盘 K 线的时刻，必须大于等于 `close_time_ms`。

- OKX 历史下载、VoyageFeed 导入及手工样本默认 `available_at_ms=close_time_ms`，代表历史模拟假设。
- OKX 实时在收到 WebSocket 帧时记录 `received_at_ms`。可用时间取收到时间、该根收盘时间和上根可用时间三者中最大值，保持处理时钟不回退。原始接收时间另存，用于核对机器时钟。实时会话使用 NTP（网络时间协议）对准机器时钟，超时用本机单调计时器，避免调整系统时钟改变等待长度。
- `bars.csv` 的数据顺序按起点升序。一个数据集只装一个来源、市场、标的和周期，键为这四项加开盘时间。条目只收已确认 K 线，同键同值只保留一次。同键已确认的 OHLC 或成交量变化直接报错，并记录首个冲突。重复收到最终帧时保留第一次可用时刻。
- 价格须为正数，成交量须非负，最高价不得小于开盘和收盘，最低价不得大于开盘和收盘，最高价不得低于最低价。周期必须整整 60,000 毫秒，起点对齐 UTC 分钟，CSV 中的时刻字段使用十进制整数文本。
- 对固定区间 `[from,to)`，筛选的是开盘时刻。OKX 历史及固定样本采用 `dense` 规则，第一根要从 `from` 开始，最后一根要在 `to` 收盘，中间每分钟一根。缺任意一根即数据失败。VoyageFeed 采用 `sparse` 规则，允许首尾和中间留空，缺口按分钟槽位计数。两种模式均要求至少一根。实时运行要求从第一根已接受的确认 K 线起连续，断线处理见第 7.3 节。

输入、成交及报告中的十进制字段用普通十进制文本，价格和数量最多 8 位小数。输出统一 8 位小数，禁用科学计数法、千位分隔符和 NaN。`volume` 表示基础资产成交数量。BTC-USDT 的基础资产是 `BTC`，计价资产是 `USDT`。VoyageFeed 以股为基础单位、模拟币为计价单位，价格分除以 100 得到模拟货币单位，数据文件分别写 `SHARE` 和 `SIM`，报告界面可展示为股与模拟币，账本和报告不得将其标为 `USDT`。

### 3.2 规范化文件、原始证据与发布

`bars.csv` 使用 UTF-8、逗号和 LF，字段名固定。

~~~csv
open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume
~~~

历史与样本的 `received_at_ms` 留空。每一行都保留在 `bars.csv` 中，运行摘要按数据内容算指纹。`dataset.json` 保存以下字段。

| 字段 | 格式及含义 |
| --- | --- |
| `schema_version` | 整数 `1` |
| `source` | `fixture`、`okx-rest`、`okx-paper` 或 `voyagefeed-rest` |
| `market`、`instrument` | 市场与标的。OKX 为 `SPOT`、`BTC-USDT`，固定样本为 `fixture-spot`、`BTC-USDT`，VoyageFeed 用实际市场 ID 与标的代码 |
| `base_unit`、`quote_unit`、`bar_ms` | 数量单位、计价单位和周期 `60000`。OKX 与样本用 `BTC`/`USDT`，VoyageFeed 用 `SHARE`/`SIM` |
| `from_ms`、`to_ms`、`row_count` | 请求区间的端点与已发布根数（JSON 整数 `int64`）。实时会话用实际边界，即首根 `open_time_ms` 与末根 `close_time_ms` |
| `time_mode`、`gap_policy` | `historical-close` 或 `recorded-receive`，`dense` 或 `sparse` |
| `missing_count`、`duplicates_ignored`、`unconfirmed_skipped` | 对齐区间后实际缺失根数、相同键重复数及未确认被丢弃的条数（JSON 整数） |
| `bars_sha256` | `bars.csv` 原始字节的 SHA-256 十六进制字符串 |

外部源下载把请求端点、参数、请求和响应时间、HTTP 状态及正文保存到 `raw/`。VoyageFeed 每个时间段的 `as_of_seq` 一并记下来。保存原文可区分交易所返回异常和本地转换错误。所有命令都对新输出目录调用 `os.Mkdir` 独占创建，父目录须先存在，目录已存在或父目录不存在时退出 4。先写临时文件、完成后改名，最后落成功清单。下载只有在 `dataset.json` 存在、元数据和 CSV 指纹相符时才可作为回测输入。失败输出保留原始证据和 `failure.json`，重试时用新目录，避免覆盖已验过的数据。

## 4. 选择策略及接收外部信号

`settings.json` 是配置文件。`mode` 只可为 `strategy` 或 `signals`，其余字段按下方契约处理。第一个解码步骤用 `json.Decoder.Token` 遍历对象，每层维护一份已出现的键，重复键或 `null` 直接退出 2。随后用带 `DisallowUnknownFields` 的解码器读入已声明的结构，检查文件末尾和必填字段。测试重复两个 `fee_bps`、嵌套参数重名、遗漏必填、尾随第二个 JSON 对象以及未知字段，均须退出 2。把验证过的配置保存到报告里，改参数时另跑一次。

~~~json
{
  "mode": "strategy",
  "strategy": {"id": "sma-target-v1", "params": {"period": 2, "long_target_base": "0.01000000"}},
  "initial_cash": "1000.00000000",
  "max_position_base": "0.01000000",
  "qty_step_base": "0.00000001",
  "price_step_quote": "0.01000000",
  "min_order_base": "0.00000001",
  "fee_bps": 10,
  "slippage_bps": 5,
  "latency_ms": 0
}
~~~

十进制金额以字符串表示。`initial_cash`、价格最小步进、数量最小步进和最小订单量必须为正。`max_position_base` 至少等于最小订单量，且这两项为最小数量步进的整数倍。`fee_bps`、`slippage_bps` 是基点，1 基点等于万分之一，允许 0–1000。`latency_ms` 为 0–600,000 的整数。这些是模拟参数，请用 `paper` 前确认用于报告的交易成本和精度。首版样例的参数只供测试。

### 4.1 运行内置策略

`internal/strategy` 维护明确的注册表。加载配置时用 ID 查构造函数，检查参数后创建空状态。v0.1 包含 `sma-target-v1`。它保留最近 `period` 根已确认 K 线的收盘价，周期允许 2–1000。短于周期时处于暖机阶段，策略只更新状态。达到周期后，用当前收盘价和包含当前价的简单移动平均值比较。大于均值时目标为 `long_target_base`，小于均值时目标为 0，相等时维持已有意向或仓位。比较可改为 `close×period` 与滚动和的比较，省掉平均值舍入。`long_target_base` 为正、符合步进且不超过上限。它还不小于 `min_order_base`：从空仓建仓时买入数量就是 `long_target_base`，小于最小下单量则每笔买入都被拒，该策略永远无法成交，加载配置时退出 2。

策略函数只接收当前及过去的收盘数据、只读账户状态和该根可用时刻。内置信号的 `source` 为 `sma-target-v1`，`id` 为本根开盘毫秒，`event_time_ms` 为本根收盘时刻。若候选目标与待执行意向相同，直接继续。没有待执行意向且目标与账户仓位相同，也直接继续。这两种跳过情况不向 `signals.csv` 写入 `unchanged` 行，区别于外部信号文件每条均留痕。其余候选照常发出信号，由引擎按第 5 节判定（例如已有待执行意向却给出不同目标时记 `ignored/pending_locked`）。策略从账本取得持仓变化，当前意向由引擎管理。配置选策略时只给 ID 和参数，首版增加策略靠添加 Go 实现并登记 ID。

### 4.2 导入外部目标仓位

`mode=signals` 时删除 `strategy` 字段，并给 `backtest` 传 `--signals <file>`。CSV 每行是一条可追查的目标仓位消息。

~~~csv
source,id,market,instrument,event_time_ms,available_at_ms,target_base
~~~

`source` 和 `id` 各允许 1–64 个 ASCII 字母、数字、点、下划线和连字符。`market`、`instrument` 必须与当前数据集一致，时刻非负，`available_at_ms>=event_time_ms`。`target_base` 可有负号，最多 8 位小数。CSV 不能解码、列数不对、时刻或精度无效、市场不匹配或字段缺失属于输入错误，整次退出 2。能够正常读出的负目标、超限或不满足数量步进，按第 5 节拒绝单条信号。`0` 表示空仓。按 `(source,id)` 去重，数值字段按解析后的值比较。内容相同的重复行记 `duplicate`，只处理一次。不同内容却使用同一个键时退出 2。排序先按可用时间，时间相同再按 `source`、`id` 的 ASCII 升序。报告保留已处理的原信号和处理理由。

信号回放以其可用时刻进入，晚到的信号按晚到时刻计算。CSV 文件的磁盘行序不代表到达顺序。信号只能配 `time_mode=historical-close` 的行情，`--capture` 和 `paper` 只接受 `mode=strategy`。区间判断优先按数据集声明的 `[from_ms,to_ms]`。可用时间落在区间外的信号记 `outside_window`。区间内如遇无成交的模拟分钟，按第 5.1 节判 `gap_skipped`，其余按时间顺序处理。

## 5. 事件时间、模拟执行和账本

### 5.1 一根 K 线处理顺序

引擎在每根确认 K 线到达后运行以下步骤。可以理解为先处理这根的开盘，再把这根的收盘告诉策略。开盘处理仅读开盘价和这之前有效的意向。

1. 如有缺口，密集数据立即报错。稀疏数据先取消缺口时仍待执行的意向，记 `gap_cancelled`，清空策略窗口。保留已成交仓位，在报表里标出缺失的净值时间段。尚未被前一根 K 线第 4 步消化的外部信号，若其可用时刻落在该缺口区间 `[gap_start,gap_end)` 内，记 `gap_skipped`（首段空缺覆盖 `[from_ms,first_open)`，中段空缺自然落在 `(prev_close,gap_end)`，尾段空缺覆盖 `(last_close,to_ms]`）。恰好等于前一根 `close_time_ms` 的信号已在前一根第 4 步进入意向，进入缺口时再按 `gap_cancelled` 取消，避免提前预知下一分钟缺口。若区间尾部存在空段，在最终关账前同样取消最后一根实际 K 线后留下的意向。
2. 外部信号模式先取可用时刻**严格早于**本根开盘且尚未处理的有效信号，按顺序交给意向入口。内置策略模式沿用前次收盘之后的待执行状态。意向一旦接受就占用唯一席位，直到执行、拒绝或取消。期间到达相同目标记 `unchanged/target_equals_pending`，有效的新目标记 `ignored/pending_locked`，本次不排队、不延后复活。下一根收盘时，内置策略可以重新判断。
3. 仅当本根有正成交量，且开盘时间严格大于 `signal.available_at_ms + latency_ms`，才尝试模拟成交。相等的一根排除，因为信号和开盘同刻时，数据未提供能赶上该开盘的证据。可用时间为 00:01:00 的信号，延迟 0 时，最早可用 00:02:00 那根的开盘。符合时间却没有成交量时累加 `zero_volume_skips`，原意向继续等下一根。正成交量仍只支持用开盘价作代理。
4. 随后推进到本根的可用时刻，将这根收盘 K 线交给内置策略，或消化剩余可用时间不晚于它的外部信号。处于本根开盘到可用时刻之间的信号，不能回头改变这根开盘的模拟成交。
5. 以本根收盘价估值，写一行净值和账户快照。正常结束还有待执行目标时，订单标 `expired/expired_end`。中断或故障收尾时标 `cancelled/session_interrupted`。保留最后确认的仓位和净值。

实时只读已确认 K 线，所以开盘模拟成交也要等本根确认消息到了才记账。成交行保存 `modeled_fill_time_ms=open_time_ms` 和 `recorded_at_ms=available_at_ms`。后者是本版回放规则中的模型记账时刻，来自保存的接收时间和数据时间。进程实际跑到这一行可能受排队和磁盘同步影响，处理耗时另记运行日志。连续回放只用已保存的模型时刻，策略处理本根收盘时可见更新后的账户。

### 5.2 成交、限制与金额

每条有效信号给出绝对目标仓位。先验证目标非负、在上限和数量步进内，违规只写 `signals.csv`，状态为 `rejected`，错误原因为 `target_negative`、`target_limit` 或 `qty_step`。无待执行意向且目标等于当前仓位时记 `unchanged/target_equals_position`。占用待执行席位之后会产生一行订单记录。执行时以 `目标−当前持仓` 得出本次数量，正数买、负数卖。小于最小订单量、卖出超过持仓、成交价舍入为 0、名义成交额为 0、买入现金不足或净卖出收入为负时整单拒绝，并释放待执行席位。相同目标若仍符合规则，下一次收盘可以再次产生信号。

计算用整数表示 8 位小数。量小于 8 位小数的有效最小值无法表达，解析时拒绝超过 8 位小数的输入。用 `big.Int` 计算乘除和中间值，再写出统一小数格式，不用 `float64` 算账。

| 计算 | 规则 |
| --- | --- |
| 模拟买价 | `open × (10000+slippage_bps)/10000`，向上取到 `price_step_quote` 的整数倍 |
| 模拟卖价 | `open × (10000-slippage_bps)/10000`，向下取到 `price_step_quote` 的整数倍，舍入成 0 则拒绝 |
| 名义成交额 | `成交价×成交数量`，买入向上、卖出向下取 8 位小数 |
| 手续费 | `名义成交额×fee_bps/10000`，向上取 8 位小数 |
| 买入记账 | 现金减少名义成交额加手续费，基础资产增加成交数量 |
| 卖出记账 | 现金增加名义成交额减手续费，基础资产减少成交数量。实际净收入为负则拒绝 |
| 净值与回撤 | 持仓市值为 `close×position` 向下取 8 位小数，净值为现金加持仓市值。历史最高净值从初始现金起算，回撤为 `(最高净值−当前净值)/最高净值`。比例输出四舍五入到 8 位小数 |

金额是研究的模拟账本。交易所真实盘口、可成交量和订单排队仍需更细的行情及执行模型。首版没有限价、部分成交、杠杆、资金费率或实盘接口。

## 6. 报告、诊断和退出码

`backtest` 和 `paper` 都把输出放进独占创建的目录，父目录须先存在。整次运行使用固定字段和稳定顺序，机器可读文件为 UTF-8。发布完整输出后才写成功版 `summary.json`。可收尾的失败写 `failure.json` 和相应状态的摘要。连摘要也无法写出时，用 stderr 和退出码追踪，未见成功摘要的目录只按中间产物检查。验收时看退出码、摘要状态和文件一致性三项。命令成功时 stdout 只有一行成功行，以 `ok out=<输出目录> mode=<模式> bars=<根数> signals=<数> fills=<数> final_equity=<值>` 开头，后面按命令再接几个字段；进度和诊断都写 stderr。实时模拟与回放的其余字段见 7.3 节。

| 文件 | 必要内容 |
| --- | --- |
| `run.json` | 配置快照、源、市场和标的、输入 CSV 及信号文件指纹、版本、回放/实时模式。回放时不加入机器当前时间，保持重复可比 |
| `signals.csv` | `source,id,event_time_ms,available_at_ms,target_base,result,reason`。结果用 `accepted`、`unchanged`、`duplicate`、`rejected`、`ignored`、`outside_window`、`gap_skipped` |
| `orders.csv` | `source,signal_id,target_base,side,qty,status,reason,zero_volume_skips`。状态包括 `filled`、`rejected`、`cancelled`、`expired`，原因区分缺口、期末、会话中断、资金和最小下单量等 |
| `fills.csv` | `source,signal_id,side,qty,price,notional,fee,modeled_fill_time_ms,recorded_at_ms,cash_after,position_after` |
| `equity.csv` | `bar_open_time_ms,available_at_ms,close,cash,position,equity,drawdown`，同一根 K 线只写一条 |
| `summary.json` | `schema_version`、`status`、`bars_processed`、`signals_count`（`signals.csv` 的记录总行数）、`fills_count`、`initial_cash`、`final_cash`、`final_position`、`final_equity`、`total_fees`、`return_ratio`、`max_drawdown_ratio`、`last_bar_open_time_ms`、`stop_reason`。计数与 `last_bar_open_time_ms` 为 JSON 整数，金额、持仓与比例为字符串，`return_ratio=(final_equity-initial_cash)/initial_cash` |
| `report.html` | 用 `html/template` 从运行结果生成。显示源和费用口径、K 线与信号/成交点、净值和回撤、成交表和数据质量。时间按 UTC 图示，缺口处断开连线 |

`signals.csv` 在 `result=accepted` 时 `reason` 留空。外部信号的判定顺序依次为格式与字段契约（不合法则整次退出 2）、`(source,id)` 去重、`[from_ms,to_ms]` 区间检查、稀疏缺口检查、目标仓位上下限与步进检查，最后再进入待执行席位与当前仓位比对。`orders.csv` 使用 1 行记录每个进入待执行状态的意向及最终结果，方向 `side`（含 `fills.csv`）统一用小写 `buy` 或 `sell`，未确定时留空。`status=filled` 时 `reason` 留空，其余原因与运行状态枚举见下表。账本统计以确认时刻处理，图上的成交按模拟时刻落到对应开盘，悬浮信息同时显示实际确认时间。HTML 在无网络的浏览器打开。超过 2000 根时，图表按时间抽样折线，保留首尾和所有信号及成交锚点，详细数据仍可从 CSV 核对。曲线坐标可用浮点数换算，实际汇总值直接显示账本算出的十进制字符串。

| 字段 | 规范枚举值 |
| --- | --- |
| `orders.csv` 的 `reason` | 拒单用 `below_min_order`、`insufficient_position`、`price_zero`、`notional_zero`、`insufficient_cash`、`negative_net_proceeds`；取消用 `gap_cancelled`、`session_interrupted`；期末未成交用 `expired_end`；成交留空 |
| `summary.json` 的 `stop_reason` | 正常跑完用 `completed`；达到 `--max-bars` 用 `max_bars_reached`；用户中断用 `user_interrupted`；上游断线／停滞／队列满／行情过期用 `upstream_interrupted`；数据契约错误用 `data_error`；本地读写故障用 `io_error`；引擎内部错误（如账本金额超出 8 位定点范围）用 `internal_error` |
| `summary.json` 的 `status` | 正常结束用 `completed`；数据契约错误、本地读写故障与引擎内部错误用 `failed`；用户中断或上游中断用 `interrupted` |
| `capture_status`（`capture/dataset.json` 与回放 `run.json`） | 正常定额结束用 `completed`；断线或用户中断后完整落盘用 `interrupted`；强杀后从连续前缀恢复用 `recovered_prefix` |
| 录制的 `stop_reason`（`capture/dataset.json`，回放时抄进 `run.json`） | `completed` 时只有 `max_bars_reached`；`interrupted` 时用 `user_interrupted`、`upstream_interrupted`、`data_error`、`io_error`、`internal_error`。回放的成功行里这个字段显示为 `capture_stop`，前缀恢复没有这个字段 |
| `failure.json` 最小字段 | `schema_version`（整数 `1`）、`command`、`source`（无外部源时留空字符串）、`exit_code`（整数）、`location`（出错时刻、文件名或行号，无则留空）、`reason`（简短机器可读码）、`message`（人类可读说明） |

| 退出码 | 使用情形 | 摘要 |
| --- | --- | --- |
| `0` | 本次命令按要求结束 | 回测及定额实时验收写 `completed` |
| `2` | 用法、配置、本地输入或数据契约错误 | 适用时写 `failed` |
| `3` | 上游连接、超时、限流耗尽或接收中断 | 实时已开跑时写 `interrupted`，下载写失败 |
| `4` | 本地读写、运行目录占用或内部执行错误 | 适用时写 `failed` |
| `130` | 用户中断 | 实时保留已写输入和可用报告，标 `interrupted` |

错误信息至少含命令或数据源、出错时刻或行号、失败原因。网络重试耗尽、数据冲突和真实无成交有不同状态。成交笔数为 0 可以是合法结果，网络验收另外看是否收到足量收盘 K 线。

## 7. 行情源和实时记录

### 7.1 OKX 历史 REST

通用生产 API 的 `GET https://openapi.okx.com/api/v5/market/history-candles` 参数为 `instId=BTC-USDT`、`bar=1m`、`limit=300`。市场公开数据无需 API Key。官方限流是每 IP 每两秒 20 次，首版单下载线程每 250 毫秒最多 1 次。不同地区按账户归属查匹配的通用端点或文档，通过 `--base-url` 配置。 [OKX 生产端点](https://www.okx.com/docs-v5/en/#overview-production-trading-services) · [历史 K 线](https://www.okx.com/docs-v5/en/#order-book-trading-market-data-get-candlesticks-history)

1. 将用户传入的 UTC `--to` 转成毫秒，首请求用 `after=to_ms`。`after` 取开盘早于游标的记录。每页解析首列，取最小 `ts` 作为下一页游标，`min_ts` 必须严格小于请求游标。
2. 同时检查 HTTP 状态和 JSON 业务字段 `code="0"`。按 `[ts,o,h,l,c,vol,volCcy,volCcyQuote,confirm]` 取字段。BTC-USDT 的 `vol` 为 BTC 量。只纳入 `confirm="1"` 和目标区间内的条目，页内页间可能出现重复，按第 3.1 节检查。
3. 遇到最小 `ts<=from_ms` 或空页结束，升序检查首尾和缺口。空页、非单调游标、截断正文或响应条数超过限制仍要得到可区分的异常。
4. 每请求超时 10 秒。100 MiB 为每次下载的原始响应累计上限，单响应上限 8 MiB，单次时间范围最多 31 天且最多 200 次请求。网络错误、HTTP 429、HTTP 5xx 和交易所明确限流码 `50011` 至多重试 3 次，依次等 1、2、4 秒。合法 `Retry-After` 若更长则采用它，超过 60 秒归入上游失败。其余业务错误直接结束。实测或本地协议桩都保存响应与状态。

### 7.2 VoyageFeed REST

读取 `GET /v1/markets/<market>/bars?symbol=<symbol>&interval=1m&from=<RFC3339>&to=<RFC3339>`，默认基址 `http://127.0.0.1:8787`。开发环境默认市场 ID `one-piece-dev`，样例标的 `D14001F4649BOP`。随实际实例替换两者。上游返回 `items` 和 `as_of_seq`，K 线只取 `complete=true`。`start_time/end_time` 转 Unix 毫秒。`open_cents/high_cents/low_cents/close_cents` 是十进制整数价格分，`volume` 是股数，整数以 JSON 字符串返回。保留分段的 `as_of_seq` 供核对。

请求总范围最多 31 天，每次窗口最多 24 小时，避开上游 2000 根上限。先用 `GET /v1/markets/<market>/status` 读取 `event_time`，它是模拟时钟而非服务器收到请求的时刻。检查请求结束不晚于该时刻向下取整到分钟的结果。比如 `event_time=2025-01-01T04:05:17Z`，可以取到 `2025-01-01T04:05:00Z` 为止。区间内允许连续若干分钟没有成交，按 `sparse` 模式记录缺口和取消待执行意向。VoyageFeed 的数量建议用整股，相关配置见 S5。模拟来源和 OKX 均走相同报告，各自标明市场、单位和输入。公司电脑 Ubuntu WSL 核对路径及版本见[资料索引](../sources/source-index.md#2026-11-23策略回测设计的行情接口核对)，原架构见[VoyageFeed 原设计](market-simulator-design.md)。

### 7.3 OKX 在线模拟和重复回放

连接 `wss://ws.okx.com/ws/v5/business`，通过公开业务频道接收一分钟 K 线。`paper --ws-url <url>` 可以选相应地区的 TLS 加密 WebSocket 端点（`wss://`），默认使用上面的通用地址。不要用带 8443 端口的地址：按 OKX 文档，那种端点在握手后会先发一条 `notice`，连接本应保持，而当前版本把任何 `notice` 都当作断线并结束连接（见第 10 节「已知限制」）。握手和订阅确认分别限制 10 秒。收到第一根有效 K 线之前，连接失败最多共尝试 3 次，间隔 1、2 秒。客户端送出以下订阅请求。

~~~json
{"id":"paper1","op":"subscribe","args":[{"channel":"candle1m","instId":"BTC-USDT"}]}
~~~

期待以下应答中的 `event`、`id` 和 `arg` 与本次请求匹配。应用只在确认订阅后处理行情，确认前到达的数据帧记录计数后忽略。

~~~json
{"id":"paper1","event":"subscribe","arg":{"channel":"candle1m","instId":"BTC-USDT"},"connId":"example"}
~~~

用数据帧中的 `arg.channel/instId` 和 `data` 检查来源。来自其他频道或标的的帧记录数目并忽略。单帧多条最终 K 线按开盘时间升序应用，同一帧共用接收时刻。先按键处理已知的最终 K 线。同键同值计重复后忽略，同键异值退出数据错误。对新键检查是否连续，未知的旧键退出数据错误。`event=error` 用业务码判断失败，`event=notice` 记录后结束本连接。20 秒没收到帧就发送 WebSocket 文本 `ping`，10 秒内须收到文本 `pong`。从订阅确认起计 120 秒，或距上一根新接受的最终 K 线满 120 秒仍无新根，都报上游停滞。新 K 线的接收时刻距自身收盘满 120 秒时也停止会话，即使心跳正常。重复帧可从计数查到，不触发行情过期或刷新收盘水位。测试用可注入的时钟模拟这些边界。`--max-bars` 取 0 或正整数，默认 0，使用正数时收到相应数量并处理完就正常结束。同一帧还有更多行时，到上限即止，原帧保留在归档中，规范化文件只写本次已处理的行。 [OKX 保活说明](https://www.okx.com/docs-v5/en/#overview-websocket) · [K 线频道](https://www.okx.com/docs-v5/en/#order-book-trading-market-data-ws-candlesticks-channel)

建连前先创建输出及 `capture/` 目录，原子保存 `run.json`（含经验证的有效配置）及 `capture/start.json`。后者记录来源、市场、标的、单位、周期、`time_mode=recorded-receive` 和 `gap_policy=dense`。写出 `capture/bars.csv` 表头并同步。这些文件建齐后才可接受第一根数据。仅当帧含本次新接受的最终 K 线时，将接收时间和原始正文保存到 `capture/raw/<递增编号>.json`，再逐根把最终 K 线写入 `capture/bars.csv`，刷新缓冲并调用 `File.Sync`，成功后才喂入引擎。每帧最多 1 MiB，超限结束会话并记错误。只含未确认、重复或心跳内容的帧累计计数。收尾时为所有完整、已校验的接受行写 `capture/dataset.json`，还要保存本次的 `capture_status` 和 `stop_reason`。至少有一根已接受 K 线才生成清单。

终端输出写在两处。进度写 stderr：订阅确认后一行「已订阅 candle1m BTC-USDT，等待第一根收盘 K 线」，此后每接受一根写一行「已录制第 i/n 根 K 线（开盘 <UTC>），收盘后 <毫秒> 毫秒收到」；不限额时只写「第 i 根」，接收时刻早于收盘时改写成「收盘前 … 毫秒收到（本机时钟可能比 OKX 慢）」。成功时 stdout 只有一行成功行，公共字段之后是 `stop=<终止原因> duplicates_ignored=<数> unconfirmed_skipped=<数>`：`unconfirmed_skipped` 是未收盘 K 线的推送行数，通常远大于 K 线根数；`duplicates_ignored` 是重复的 K 线行数；两者只是记录，丢了多少根看 `capture/dataset.json` 的 `missing_count`。失败或中断时 stderr 先写以 `quay paper: ` 开头的错误行（可能不止一行），最后一行说明输出目录里留下了什么：零根时是「已保留输出目录 <目录>（尚未录到 K 线，没有清单，不能回放）」，后接按终止原因给的建议；已经录到根数时写明根数，有清单的写 `capture_status` 与回放命令，没有清单的写明只取连续前缀，或者写明不能回放的原因。

会话接受第一根之后，遇断线、缺口、队列已满、过期行情或同键冲突，冻结整场会话，取消待执行意向，保存最后连续位点。网络和迟到按 `interrupted` 退出 3，输入冲突按 `failed` 退出 2，文件写入等本地故障按 `failed` 退出 4。用户中断退出 130，摘要标 `interrupted`。下一次启动使用新目录和新账本状态。可以另行下载断线期间的历史行情研究，原账户不会补填旧开盘的成交。故障收尾一律使用 `session_interrupted` 取消尚未兑现的意向。

`backtest --capture <paper_dir>/capture` 使用保存的可用时间回放，只接受 `mode=strategy`。默认取父目录 `run.json` 的配置，显式 `--config` 视为另一次实验，两个模式都用新输出目录。`run.json` 的 `config_sha256` 相应有两种取法：`paper` 与默认回放记规范化配置的指纹，默认回放沿用父目录 `run.json` 的值；`backtest --dataset --config` 与显式给 `--config` 的回放记配置文件原始字节的指纹。所以即使配置内容相同，显式给 `--config` 的回放与默认回放的 `run.json`、`report.html` 也会不同。回放成功时 stdout 的成功行在公共字段之后是 `capture_status=<原录制状态> capture_stop=<原录制的终止原因>`，后一个字段只在前缀恢复时没有。回放报告的 `status` 表示这次命令，另在 `run.json` 用 `capture_status` 与 `stop_reason` 保留原录制状态与终止原因。已落清单的会话须先校验指纹，并以原会话的完成或中断状态处理期末意向。若强制终止留下 `capture/start.json`、`run.json` 和 CSV 但没有清单，仅取完整可校验的连续前缀，最后无 LF 结束的半行可以忽略，完整行坏掉或没有有效 K 线就退出 2。此种回放的 `capture_status=recovered_prefix`，以中断规则处理期末意向。正常完成的实时会话和原配置回放的成交、净值应逐字节一致。

## 8. 五根 K 线的手算样本

S1 将下列三份文本保存到 `testdata/golden/`，用固定内容验算。样本标签为 `fixture/fixture-spot/BTC-USDT`，计价单位 `USDT`。价格和费用为了方便手算而设，实际运行的手续费与滑点由 `settings.json` 配置。

`bars.csv`

~~~csv
open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume
1735689600000,1735689660000,1735689660000,,100.00000000,100.00000000,100.00000000,100.00000000,10.00000000
1735689660000,1735689720000,1735689720000,,100.00000000,101.00000000,100.00000000,101.00000000,10.00000000
1735689720000,1735689780000,1735689780000,,110.00000000,110.00000000,110.00000000,110.00000000,10.00000000
1735689780000,1735689840000,1735689840000,,120.00000000,120.00000000,120.00000000,120.00000000,10.00000000
1735689840000,1735689900000,1735689900000,,120.00000000,120.00000000,120.00000000,120.00000000,10.00000000
~~~

`signals.csv`

~~~csv
source,id,market,instrument,event_time_ms,available_at_ms,target_base
fixture,buy-1,fixture-spot,BTC-USDT,1735689660000,1735689660000,1.00000000
fixture,sell-1,fixture-spot,BTC-USDT,1735689780000,1735689780000,0.00000000
~~~

`signals-settings.json`

~~~json
{
  "mode": "signals",
  "initial_cash": "1000.00000000",
  "max_position_base": "1.00000000",
  "qty_step_base": "0.00000001",
  "price_step_quote": "0.01000000",
  "min_order_base": "0.00000001",
  "fee_bps": 100,
  "slippage_bps": 100,
  "latency_ms": 0
}
~~~

样本从 2025-01-01 00:00 UTC 开始。`buy-1` 在 00:01 可用，00:01 那根已经到开盘时刻，00:02 才买。`sell-1` 在 00:03 可用，00:04 才卖。所有买卖数量都为 1，手续费和滑点均为 1%。

| 开盘时刻 | 模拟成交 | 收盘后现金 | 收盘后持仓 | 净值 |
| --- | --- | --- | --- | --- |
| 00:00 | 空 | 1000.00000000 | 0.00000000 | 1000.00000000 |
| 00:01 | 空 | 1000.00000000 | 0.00000000 | 1000.00000000 |
| 00:02 | 买 1，111.10000000，费 1.11100000 | 887.78900000 | 1.00000000 | 997.78900000 |
| 00:03 | 空 | 887.78900000 | 1.00000000 | 1007.78900000 |
| 00:04 | 卖 1，118.80000000，费 1.18800000 | 1005.40100000 | 0.00000000 | 1005.40100000 |

摘要必须是 `bars_processed=5`、`signals_count=2`、`fills_count=2`、`total_fees="2.29900000"`、`final_equity="1005.40100000"`、`return_ratio="0.00540100"`、`max_drawdown_ratio="0.00236954"`。买入行的模拟与记录时刻为 00:02、00:03，卖出行是 00:04、00:05。

## 9. 实施顺序与验收

每一关完成时保留所用 Go 版本、命令、退出码和关键输出。上游线上测试独立于本地测试。把输入固定成测试文件，把配置、数据指纹和摘要留在运行目录，其他开发者可以在不连 OKX 的情况下复现大部分问题。

### S0 建好空工程和命令

确认本机已安装 Go 1.25 及以上版本并执行 `go version`（如新装可按官方下载页核对 SHA-256，本机已有 `go1.25.14` 可直接复用，无需另装工具链）。以下命令从空项目根运行。 [Go 下载页](https://go.dev/dl/) · [Go 安装说明](https://go.dev/doc/install)

~~~sh
export GOTOOLCHAIN=local
go version
go mod init example.com/quay
go mod edit -go=1.25
mkdir -p cmd/quay internal/domain internal/dataset internal/source/okx \
    internal/source/voyage internal/strategy internal/engine internal/report \
    testdata/golden bin out
~~~

实现 `version`、`--help` 和下表的参数。每一关新增代码后用 `go build -o bin/quay ./cmd/quay` 重建，再执行命令，避免测到上一次的二进制。验收 `bin/quay version` 打印 `quay v0.1.0 schema=1`，无参数或不认识的选项退出 2，`--help` 退出 0。

| 入口 | 参数和默认值 |
| --- | --- |
| `sample` | 必填 `--out`。固定生成第 8 节的样本数据集 |
| `validate` | 必填 `--dataset`。检查元数据和数据文件，一行输出行数、缺口及来源 |
| `fetch --source okx` | 必填 `--from`、`--to`、`--out`，可选 `--base-url`。只处理 BTC-USDT 现货 1m |
| `fetch --source voyagefeed` | 必填 `--market`、`--instrument`、`--out` 和时间范围，可选 `--base-url`。时间范围为 `--from/--to` 或 `--last <N>m` |
| `backtest` | `--out` 必填，`--dataset` 与 `--capture` 二选一。前者必填 `--config`，后者默认用录制配置。只有 `mode=signals` 时才须额外给 `--signals` |
| `paper` | 必填 `--config`、`--out`，可选 `--max-bars`、`--ws-url`。只运行 BTC-USDT 的内置策略 |

显式时间区间使用 RFC 3339 格式的 UTC 时间，如 `2025-01-01T00:00:00Z`。起止均须对齐分钟，且结束晚于开始。默认地址见第 7 节。`--base-url` 只给协议、主机和可选端口，REST 路径由适配器追加。OKX 的 `--base-url` 要求 HTTPS，VoyageFeed 本地端可用 HTTP。`--ws-url` 填含路径的完整 WSS 地址，例如 `wss://ws.okx.com/ws/v5/business`。自动测试把 `httptest` 的服务地址与客户端传入内部适配器，这样可以在本机测协议并保留 CLI 的 TLS 校验。

所有示例中的 `out/名字` 首次运行时使用。第二次按需要追加 `-2` 等新后缀，并在后续命令里引用同一个新路径。只读的输入数据集可以复用。

### S1 导入样本并检查数据集

写好 `internal/domain` 与 `internal/dataset`。把第 8 节的文本复制到 `testdata/golden/`。样本命令从当前包的 `sample.csv` 嵌入，用 `//go:embed sample.csv` 和下方的复制命令。测试读 `testdata/golden/bars.csv` 对照内嵌字节，相互一致。

~~~sh
cp testdata/golden/bars.csv internal/dataset/sample.csv
go build -o bin/quay ./cmd/quay
bin/quay sample --out out/golden-data
bin/quay validate --dataset out/golden-data
~~~

验收输出 `ok rows=5 missing=0 source=fixture`。将数据集副本中任意一个价格改动一位，验证须退出 2。用测试数据分别构造缺第一根、缺中间、反向时间、相同键不同值和高低价不合法的输入。`sample` 从任意工作目录启动都应能生成同一份样本。`validate` 逐项检查 `dataset.json`、CSV 内容和指纹，出错时指出文件与原因。

### S2 跑通排序、策略和模拟账户

按第 4–5 节先完成外部信号路径，生成 `signals.csv`、`orders.csv`、`fills.csv` 和 `equity.csv`。再实现内置策略路径；运行下方第二条命令前，先将[第 4 节](#4-选择策略及接收外部信号)的 `settings.json` 示例保存为 `testdata/golden/sma-settings.json`（与第 8 节的三份样本文件放在同一目录）。`backtest` 携带 `--dataset` 时必填 `--config`。

~~~sh
go build -o bin/quay ./cmd/quay
bin/quay backtest --dataset out/golden-data \
    --config testdata/golden/signals-settings.json \
    --signals testdata/golden/signals.csv --out out/golden-run
bin/quay backtest --dataset out/golden-data \
    --config testdata/golden/sma-settings.json --out out/sma-run
~~~

外部路径核对第 8 节的两个成交点和全部金额。内置路径的第一根处于暖机，00:01 那根的收盘价 101 高于两个收盘的均值 100.5，产生目标 0.01。严格时序使它从 00:03 那根的开盘成交，按第 4 节的价格、滑点和手续费预期为买价 120.06000000、名义金额 1.20060000、费用 0.00120060、现金 998.79819940、持仓 0.01000000、期末净值 999.99819940。

单元测试另覆盖同刻信号、迟到、多根延迟、锁定期间的新目标、ID 重复和冲突、超限、余额不足、零量开盘、零名义额、末尾未成交及模拟稀疏缺口。固定迟到反例为 00:01 的先到意向可在 00:02 模拟成交，其反向新目标到 00:02:00.100 才可用，不能撤掉老意向。保持前几根的输入不变，增删后续 K 线，比较截断前的信号、成交和净值前缀，排除终止时标记的待单状态，由此检验策略是否用了未来数据。价格舍入、费用、现金和持仓逐项断言。

### S3 生成运行结果和图表

按第 6 节加入稳定输出、报告和结束标记。生成 HTML 前用内部模板嵌入必要坐标与时间。净值与回撤各保留单位或比例标识，费用显示计价单位。

~~~sh
go build -o bin/quay ./cmd/quay &&
bin/quay backtest --dataset out/golden-data \
    --config testdata/golden/signals-settings.json \
    --signals testdata/golden/signals.csv --out out/golden-report &&
bin/quay backtest --dataset out/golden-data \
    --config testdata/golden/signals-settings.json \
    --signals testdata/golden/signals.csv --out out/golden-repeat &&
diff -r out/golden-report out/golden-repeat
~~~

`diff -r` 应退出 0：两次运行的七个文件（四个 CSV、`report.html`、`run.json`、`summary.json`）逐字节一致，且目录恰为这七个文件。任一前序命令失败都会立刻停止后续比较。浏览器直接打开 `out/golden-repeat/report.html`，核对两笔交易和净值。确认图表里的信号与成交点出现于不同分钟。重复指定同一个输出目录应退出 4，原报告内容不变。

### S4 接入 OKX 历史行情

先用 `httptest` 建测试服务器，分别返回正常的逆序多页、重复条目、同键变化、未确认行、429 后成功、200 但业务失败、游标停滞和缺一分钟。测试服务器核对请求的 `after` 和 `limit`。按游标返回匹配的页面，在页内打乱行序，规范化的 CSV 仍须一致。

实测时任选最近 1–3 天内已结束的 6 小时 UTC 窗口（下方以 `2026-11-20` 为例，避免过早的 1 分钟历史被交易所窗口截断）。

~~~sh
go build -o bin/quay ./cmd/quay
bin/quay fetch --source okx --from 2026-11-20T00:00:00Z \
    --to 2026-11-20T06:00:00Z --out out/okx-6h
bin/quay validate --dataset out/okx-6h
bin/quay backtest --dataset out/okx-6h \
    --config testdata/golden/sma-settings.json --out out/okx-run
~~~

上游覆盖完整时应获得 360 根确认 K 线，至少请求两页。验证报告标 OKX、SPOT、BTC-USDT 和 USDT，和样本结果分别核验。无法访问官网、上游分页失败或实际缺分钟时按第 6 节报错，保留请求日志和失败详情。

### S5 接入 VoyageFeed 对照

先用本地样本服务器返回一页含两根已确认、一根未确认的模拟 K 线，验证分、股和结束时间的换算。再构造跨空分钟的用例，检查取消待执行意向、清空策略窗口、报表标识以及仍持有仓位的处理。

先参照原项目 README 启动开发市场。公司电脑 Ubuntu WSL 的 checkout 可执行 `cd /home/zxz/personal/voyage-feed`、`docker compose up -d --build --wait`（位置及版本登记见[资料索引](../sources/source-index.md#2026-11-23策略回测设计的行情接口核对)）。用 `curl -fsS http://127.0.0.1:8787/v1/markets/one-piece-dev/status` 检查 `state=running`、`event_time` 和 `market_id=one-piece-dev`。模拟分钟不足或标的成交稀少时，可以缩短到 `--last 5m` 或等待多积累几根确认 K 线。`--last` 接受 1–1440 分钟，以该状态响应的模拟时间向下取整作为结束时点。验证后回到 quay 根目录执行下方命令。

把第 4 节 JSON 保存到 `testdata/golden/voyage-settings.json` 的独立副本，将 `strategy.params.long_target_base`、`max_position_base`、`qty_step_base` 和 `min_order_base` 都改成 `"1.00000000"`。此配置以整股交易。

~~~sh
go build -o bin/quay ./cmd/quay
bin/quay fetch --source voyagefeed --base-url http://127.0.0.1:8787 \
    --market one-piece-dev --instrument D14001F4649BOP --last 30m \
    --out out/voyage-bars
bin/quay validate --dataset out/voyage-bars
bin/quay backtest --dataset out/voyage-bars \
    --config testdata/golden/voyage-settings.json --out out/voyage-run
~~~

报告标明模拟市场 ID、股和模拟币。缺口计数可与原 `/bars` 返回对照，样本取得的 K 线少于 `period` 时允许零交易。至少一笔整股成交的情况由固定协议桩另外验收。

### S6 录制并重复运行实时模拟

先用 `go get` 引入 WebSocket 模块，在 `internal/source/okx` 写好实际 `import "github.com/coder/websocket"` 的适配器代码后再执行 `go mod tidy` 和构建，避免在代码尚未引用前被 `go mod tidy` 清掉依赖。保留 `go.mod` 与 `go.sum`。

~~~sh
go get github.com/coder/websocket@v1.8.15
# 完成 internal/source/okx 实时适配器并导入该包后执行下方命令
go mod tidy &&
go mod verify &&
go build -o bin/quay ./cmd/quay
~~~

从协议桩验收订阅确认、文本心跳、未完成行、重复完成行、突然断线、连接卡住、确认行缺失、过期帧、正常短延迟以及已写输入但报告写失败。测试把本地 WebSocket 服务地址传给内部适配器，以注入的时钟验证边界。桩传来第 1 根后断开时，输出目录仍可查已保存的行，`summary.json` 显示 `interrupted`，零根有效 K 线时没有成功的回放数据集。用有待单的桩测中断取消，并比对采集回放的 `orders.csv` 和记录的来源状态。

~~~sh
bin/quay paper --config testdata/golden/sma-settings.json \
    --max-bars 6 --out out/okx-paper &&
bin/quay backtest --capture out/okx-paper/capture --out out/okx-paper-replay &&
cmp out/okx-paper/signals.csv out/okx-paper-replay/signals.csv &&
cmp out/okx-paper/orders.csv out/okx-paper-replay/orders.csv &&
cmp out/okx-paper/fills.csv out/okx-paper-replay/fills.csv &&
cmp out/okx-paper/equity.csv out/okx-paper-replay/equity.csv
~~~

一轮六根实际验收约需 5 至 6 分钟，订阅后第一根最多再等 1 分钟。收到并处理六根确认 K 线后主动收尾，返回 0。用 Ctrl-C 中断时退出 130，已录到的部分仍可回放。录制文件位于输出目录的 `capture/` 下，将这个路径传给 `backtest --capture`，并为回放另选新输出目录。采集的 `received_at_ms` 可回查，回放复用保存的时刻；`signals.csv`、`orders.csv`、`fills.csv`、`equity.csv` 四个账本都应逐字节相同。策略零交易时，成交文件只有标题也可以通过此关。如果当时 BTC-USDT 实时价格偏高，使 `0.01 BTC` 加上滑点和手续费超过样例配置的 `1000 USDT`，`orders.csv` 会按现金不足记录拒绝，属于正常校验结果，需要实测线上成交时另建配置调高 `initial_cash` 或调低 `long_target_base`。用本地桩检验一次成功的模拟成交和一次断线取消。上游不可达时，把失败信息单列，保留联网验收未完成。

### S7 最终核对

~~~sh
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
go mod verify
go build -o bin/quay ./cmd/quay
~~~

竞争检测需要 Go 支持的平台、启用 cgo 及可用的 C 编译器。Linux 或 WSL 上可先装发行版的 C 编译工具链。每次验收保存版本、命令、退出码及关键输出。检查系统的输入只有已确认行情、策略配置或外部信号。报告说明每笔模拟交易从哪条信号来、在哪根开盘成交、现金和持仓如何变动。能从保存的实时输入再次得到同样的账本结果，才算接通采集到回测的完整路径。

## 10. 扩展按实际问题推进

一旦要验证挂单能否成交，就应开始保存逐笔和盘口变化，加入数据新鲜度、价差、成交量上限和队列位置的假设。研究分钟规则时可以先把问题限定在 K 线上。要判断跨参数的效果，分开研究区间、参数筛选区间与样本外验证区间。产出稳定之后，根据数据体积和查询时延决定是否迁入列式文件和嵌入式分析库。

如果往后要接实时外部信号，可以增加本机 HTTP 入站接口，先把信号带接收时间追加到持久日志，由单一引擎处理，继续沿用来源、ID、去重和迟到规则。账户与交易所连通是独立阶段，还会增加订单确认、撤单、限额、断线和状态核对。当前程序的所有成交都由模拟器计算。

### 已知限制

下面几条是 2026-12-09 收口时确认过、暂不修改的行为。明细与去留在实施记录的 S7 挂起清单里。

| 现象 | 影响 | 规避 |
| --- | --- | --- |
| 实时模拟把任何 `event=notice` 都当作断线，不按 `code` 区分。按 OKX 文档，带 8443 端口的端点在握手后会先发一条 `notice`，连接本应保持 | 指到那种端点时，首根前会尝试 3 次，每次都以「收到断连通知」结束，最后零根、退出 3 | 用默认的通用地址，不要给 `--ws-url` 指带 8443 端口的地址 |
| 文本心跳的路径只有离线用例证明：OKX 推送约每秒一行，20 秒没帧才发 `ping`，线上验收时一次都没触发。`unconfirmed_skipped` 只计数，不带时间戳 | 线上证据不覆盖「无帧 20 秒后发 ping、10 秒内等 pong」这条路径；未收盘行只看得到总数 | 无需操作。评估断线风险时知道这条路径没有线上样本 |
| 「已订阅」与进度行在消费循环里同步写 stderr，写失败被忽略 | stderr 接到没人读的管道时，按每分钟一行、管道 64 KiB 估算约 11 小时后堵满，消费循环会卡住且没有超时；stderr 被关闭时进程以 SIGPIPE 结束，已录到的部分走前缀恢复 | 长时间运行时把 stderr 重定向到文件，或者用 `--max-bars` 限额 |
| 只有 Ctrl-C（SIGINT）按用户中断收尾、退出 130；SIGTERM 是默认处置，不做收尾 | 被 SIGTERM 结束的会话没有清单，回放只取连续前缀 | 要中断时用 Ctrl-C；被 SIGTERM 结束后，回放的结果以前缀为准 |
| 写清单失败时，`failure.json` 里 `bars_sha256` 为空，`row_count` 取的是引擎处理过的根数 | 失败目录里这两个字段不能当真 | 以 stderr 收尾行里的根数（已同步的行数）和 `capture/bars.csv` 为准 |
| 实时录制的 `capture/raw/` 没有文件数与总量的上限，只有单帧 1 MiB 的限制 | 不限额长时间运行会持续占用磁盘 | 用 `--max-bars` 限额，或运行后清理不再需要的输出目录 |
| 成功路径不记首根前的连接尝试次数 | 只能由「已订阅」一行在 stderr 里的行数间接推出 | 需要时看 stderr |
| `fetch --base-url` 的两处报错不够完整：空主机加坏端口时只报端口，不提缺主机名；`https://:443` 的「缺少主机名」不带「请改为」 | 报错要多读一步才知道怎么改 | 按 7.1 节的格式给全协议与主机名 |
| 把录制输出目录（不是它的 `capture/` 子目录）传给 `backtest --capture` 时，报错是「start.json: 文件不存在」，没有提示应该用子目录 | 报错没有直接指出改法，退出 2，不建输出目录 | `--capture` 指到 `<输出目录>/capture`；`paper --help` 里 `--out` 的说明与失败时的收尾行给出的都是这个完整路径 |
