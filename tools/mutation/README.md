# quay 变异测试

变异清单保留 S3 的 180 个编号，并加入 171 个带 `S4-` 前缀的编号。S3 的历史结果对应本地 Git 提交 `c494efd`，在该提交上有 179 个变异被杀死，`TS-T2` 存活。当前清单已随 S4 代码更新，S3 的历史重建命令和结果见下文。

## 目录内容

| 路径 | 内容 |
| --- | --- |
| `mutations.py` | 当前 352 个变异的编号、分组、原串和替换串（S4 收口时 351 个，S7 订正三条、新增一条，见「S7」） |
| `mutations-s6.json` | S6 的 26 项变异定义，原样取自 `out/s64-final.ni1M5I/mutation-definitions.json`（见「S7」） |
| `run_all.py` | 运行器（Python 3，标准库） |
| `run_limited.sh` | 启动器之一：`systemd-run --user --scope`，进程在 systemd scope 里 |
| `run_docker.sh` | 启动器之一：硬限额容器，用在 systemd scope 建不出硬限额的时候（见「启动器」） |
| `merge_results.py` | 带断言的合并脚本，由三份结果生成 `all-results-s4.tsv`（见「合并」） |
| `t36_full_output.sh` | 对一个编号跑完整的 `go test`，输出不截断地存盘，用来核对回执里被截断的项 |
| `all-results.tsv` | 在 `c494efd` 上跑全量的逐条结果，180 行 |
| `all-results-s4.tsv` | S4 的最终逐条结果，351 行，由四组来源合并（见「S4 最终结论」） |
| `all-results-s4.identity.json` | 上一份表的指纹、各输入的 sha256、四组源码指纹与限额 |

`src/`、`work/` 与 `logs/` 每次运行在证据目录里重新生成，不入库。

`src/` 可以重新导出：`mkdir -p src && git -C /home/zxz/personal/quay archive c494efd | tar -x -C src`。

## S3 历史运行方式

```bash
cd /tmp/quay-mutation-rebuild
export QUAY_MUT_SRC=/tmp/quay-mutation-rebuild/src

python3 run_all.py --list            # 列出 180 个定义，不需要源码
python3 run_all.py --check           # 只校验定义：原串恰好一次、gofmt、go build、go vet（约 50 秒）
python3 run_all.py                   # 全量，写 all-results.tsv（约 11 分钟）
python3 run_all.py --only C1,TS-T2   # 只跑指定编号，默认写 partial-results.tsv
python3 run_all.py --group 截断      # 只跑一个主题组，默认写 partial-results.tsv
```

运行器对每个变异做的事：

1. 在 `work/` 下建一份独立的源码副本（目录名带随机后缀），用完即删；除了这些副本，运行器不删除任何东西。
2. 逐处校验原串在该文件里恰好出现一次并替换；改动的 `.go` 文件先 `gofmt -l` 检查、再 `gofmt -w`。S3 的 180 个定义的替换串本身都是 gofmt 的结果，这一步不会改动内容。
3. `GOTOOLCHAIN=local go build ./...`，再 `go vet ./...`；任一失败记为 `invalid`。
4. `GOTOOLCHAIN=local go test -count=1 ./...`。当前运行器能识别到失败用例时记为 `killed`，全部通过记为 `survived`，测试命令失败但无法定位到用例时记为 `error`。

其他约定：

- 当前运行器的并行度上限是 1（S3 那几次全量是 4 路）。Go 工具链和模块解析使用 `GOPROXY=off`、`GOSUMDB=off`、`GOTOOLCHAIN=local`。HTTP 测试的网络隔离见下文。
- 全量运行前先在未变异的副本上跑一遍 build、vet、test，不全是 survived 就中止（`--no-baseline` 可跳过）。
- Go 测试自身超时记为 `timeout`。运行器另设 180 秒上限（构建、vet、测试各一次），到期按进程组终止。
- 原串找不到或不唯一、gofmt 报错时记为 `error`。这是定义有误，要改定义，不算 `invalid`。
- `--only`、`--group` 的局部重跑默认写 `partial-results.tsv`，不会覆盖 `all-results.tsv`（RECORD 第 1151 行记过一次结果文件被局部重跑覆盖的事故）。局部重跑只更新选中编号的日志，日志首行带写入时间。

## all-results.tsv 各列

| 列 | 含义 |
| --- | --- |
| 编号 | 与 RECORD 一致 |
| 提出方 | 主 Agent（首轮）／量化席／测试席／主 Agent（为开发席、测试席或量化席的意见补写） |
| 主题 | RECORD 的分组标题；175 清单之外的 5 个记为「后续新增」 |
| 文件 | 被改的源码文件，相对路径；多处用分号连接 |
| 状态 | `killed`、`survived`、`invalid`（运行器另有 `error`、`timeout`、`resource`；`resource` 指 cgroup 里出现 OOM 或子命令被 SIGKILL，运行器停止调度） |
| 杀死它的用例 | `包:用例`，分号连接；子用例写成 `父/子`；存活时为空 |
| 耗时秒 | 建副本、施加、build、vet、test 的墙钟时间；每次运行都不同 |

## 基线结果（`c494efd`）

- 时间 2026-11-26，Go 1.25.14，WSL2 Linux。命令：`QUAY_MUT_SRC=.../src python3 run_all.py`。
- 未变异的副本：build、vet 通过，`go test -count=1 ./...` 全部 `ok`，10.79 秒。
- **180 个变异：killed 179、survived 1（`TS-T2`）、invalid 0、error 0。** 4 路并行 637 秒（不含基线检查）；单个变异 2.4 至 29.8 秒，中位 14.4 秒。
- 同一套定义先后跑了两次完整全量（671 秒、637 秒），180 条的状态与杀死用例集合逐条相同。

| 主题 | 条数 | 杀死 | 存活 |
| --- | ---: | ---: | ---: |
| 图表 | 20 | 20 | 0 |
| 其他 | 7 | 7 | 0 |
| 抽样 | 8 | 8 | 0 |
| 量化席 | 45 | 45 | 0 |
| run.json | 7 | 7 | 0 |
| 摘要 | 6 | 6 | 0 |
| 截断 | 10 | 10 | 0 |
| 测试席 | 32 | 31 | 1（`TS-T2`） |
| 写入 | 6 | 6 | 0 |
| 新增行为 | 20 | 20 | 0 |
| 后续新增 | 5 | 5 | 0 |
| 开发席等价 | 10 | 10 | 0 |
| 测试席等价 | 2 | 2 | 0 |
| 量化席文字 | 2 | 2 | 0 |

按提出方：主 Agent 首轮 64 个全杀死；量化席 45 个全杀死；测试席 32 个里 31 个杀死；主 Agent 补写 39 个（新增行为 20、后续新增 5、开发席等价 10、测试席等价 2、量化席文字 2）全杀死。与 RECORD 第 1167 行（64、45、31/32、37）和第 1235 行（179、1、0，存活的只有 `TS-T2`）一致。

## 与 RECORD 的对账

### 条目数

| 来源 | 条数 |
| --- | ---: |
| RECORD 第 1010–1062 行的折叠清单「统一变异清单（175 个）」：图表 20、其他 7、抽样 8、量化席 45、run.json 7、摘要 6、截断 10、测试席 32、写入 6、新增行为 20、开发席等价 10、测试席等价 2、量化席文字 2 | 175 |
| 第 1153 行：确认轮新增 `X-markers-under-columns`、`X-tail-any-gap`、`X-tail-first-gap` | 3 |
| 第 1220、1235 行：增量确认轮新增 `X-untitled-above-columns`、`X-untitled-keep-title` | 2 |
| 本清单 | 180 |

后 5 个在 RECORD 里没有分组标题，这里单列为「后续新增」。RECORD 第 1167 行把前 3 个并入「主 Agent 补写 37 个」，其中 `X-tail-any-gap`、`X-tail-first-gap` 原是测试席的两个探针（第 1140 行）。

### 结果

RECORD 三次全量是 174/1/0（175 个）、177/1/0（178 个）、179/1/0（180 个），存活的都是 `TS-T2`。本运行器在 `c494efd` 上是 179/1/0，存活的是 `TS-T2`。RECORD 正文点名「被哪个用例杀死」的几条也都对得上：`X-drawdown-axis-not-zero` 死于 `TestAxisCoverageAndTightness`（第 1139 行），`X-tail-any-gap` 与 `X-tail-first-gap` 死于 `TestSignalAtWindowEnd`（第 1140 行），`X-markers-under-columns` 死于 `TestHoverTextsMatchLedger`（第 1134 行），`X-untitled-above-columns` 死于 `TestAggregatedHoverThreshold`、`X-untitled-keep-title` 死于 `TestMergedSignalsAtSameSlot`（第 1219 行）。

### 与 RECORD 原运行器的差异

- 原运行器的逐条结果（`/tmp/quay-mutation/all-results.tsv`）已丢失，RECORD 正文只有总数，所以逐条的杀死用例集合无从比对。
- 本运行器按任务要求跑 `go test ./...` 的全部包。RECORD 第 1000 行说 175 那次只跑 `internal/report`、`internal/engine`、`cmd/quay` 三个包，所以这里的杀死用例里会多出 `internal/dataset` 等包的条目（例如 `O1`、`O2`）。
- 本运行器在测试之前先做 `go build` 与 `go vet`。RECORD 没有说明原运行器有没有这一步。

## 「等价」条目（单列）

RECORD 里带「等价」字样的有三处，含义并不相同：

| 条目 | RECORD 的归类 | 本次 |
| --- | --- | --- |
| `TS-T2`（测试席） | 说明末尾标「【等价，存活】」（第 1042 行），是三次全量里唯一的存活项 | **存活** |
| `X-failed-data-error`（开发席等价） | 「对真实输入等价但已被用例钉住」（第 1006 行） | 杀死，`cmd/quay:TestReviewFailedRunScope` |
| 开发席等价组其余 9 条、测试席等价组 2 条 | 组名带「等价」，RECORD 的全量结果里全部被杀死 | 全部杀死 |

组名里的「等价」按 RECORD 第 878、1000 行的用法，指主 Agent 把各席的定向变异「改写成能编译的等价变异」，即同一故障的另一种写法，不是「与原程序等价」。RECORD 明确标为等价并存活的只有 `TS-T2`。本清单照此处理：`TS-T2` 按说明把间距条件写成恒真，没有为了让它被杀死而改义；两个「等价」组的条目按各自的一句话说明实现，结果都是被杀死。

开发席等价 10 条与测试席等价 2 条的杀死用例（只列顶层的用例名）：

| 条目 | 杀死它的用例 |
| --- | --- |
| `X-drawdown-axis-not-zero` | `report:TestAxisCoverageAndTightness`，另有 `cmd/quay` 的 5 个 |
| `X-equity-axis-no-initial` | `report:TestEquityAxisIncludesInitialCash` |
| `X-failed-at-minus-one` | `cmd/quay:TestReviewFailedRunScope` |
| `X-failed-data-error` | `cmd/quay:TestReviewFailedRunScope` |
| `X-fill-y-coupling` | `report:TestFillMarkerYUsesOwnPrice` |
| `X-left-margin-fixed` | `report:TestLeftMarginFitsWidestLabel` |
| `X-rename-no-cleanup` | `report:TestOSFSWriteFileAtomic` |
| `X-sparse-replay` | `cmd/quay:TestS3FailureRunFixtures` |
| `X-tick-count-cap` | `report:TestDiffAxis`、`TestDiffAxisSpanEnumeration`、`TestAxisTickCountSweep` |
| `X-tmpfail-no-cleanup` | `report:TestOSFSWriteFileCleansUpAfterPartialWrite` |
| `X-expand-env`、`X-lookup-env` | `report:TestASTGuard` |

## 取舍与修正过的定义

RECORD 只留下一句话说明，原始定义已丢失。下面这些条目说明有歧义，或者我第一版的实现与说明有出入，取舍都写在了 `mutations.py` 各条的 `note` 里。

### 首轮全量时存活、修正后被杀死的两条

- **C1 信号画在产生它的那一分钟而不是可用时刻所在分钟。** 第一版直接用 `sg.EventTimeMS` 定落点，结果存活：引擎给策略信号记的 `event_time_ms` 是「本根收盘时刻」，historical-close 下它与可用时刻相同，这样改与原程序没有差别。现在的写法是按事件时刻所在的分钟定落点，并把恰在分钟边界上的时刻算作刚结束的那一分钟（左闭右开）：收盘时刻属于产生它的那根 K 线，SMA 信号于是落回产生它的那一根。悬浮与 `data-t` 不变。
- **C3 抽样阈值写成大于等于。** 第一版只改了 `Sample` 的恒等条件，结果存活：阈值判断在 `c494efd` 里有两处，而恰 2000 根时桶宽为 2，每桶的首尾根就是全部根，只改这一处是等价的。现在两处一起改（`Sample` 与 `buildCharts` 的 `sampled`），死于 `TestSampleThresholdSides`，即 RECORD 第 877 行说为它补的那个用例。

### 拿不准的（RECORD 没有留下原始定义，按说明反推）

- **P8 纵轴按保留点而不是全部 K 线取范围。** 取成「价格纵轴的高低价范围只扫抽样后不含锚点的常规保留点」。如果按含锚点的保留点取范围，最高价、最低价所在的根自己就是锚点，结果与原程序相同。RECORD 第 947 行说首轮的 P8 其实是「只扫前一半 K 线」，与清单文字不符，这里按清单文字写。
- **X-drawdown-axis-not-zero 回撤纵轴不从 0 起。** 下界取最大回撤的一半。依据是 RECORD 第 1139 行：这条原先在「夹具回撤恒为 0」时没有检出力。若取「回撤的最小值」，回撤非负且首根恒为 0，下界恒为 0，与原程序等价。
- **QS-Q17 最大回撤所在根不并入锚点。** 写成 `anchor[ddAt] = false`，它会把同一根上原本由信号点建立的锚点一并清掉，所以能被杀死。抽样规则本身保留回撤最大值所在的根；如果写成「只是不额外加」，就是等价的。
- **X-tail-any-gap、X-tail-first-gap、X-markers-under-columns。** RECORD 只有编号与出处，没有一句话说明。前两条按第 1140 行 `TestSignalAtWindowEnd` 新增的两段数据反推（「只要有缺口就把区间终点归进色带」「区间终点归到第一段色带」），后一条按第 1134 行的描述（带说明的标记挪到悬浮列之下）。
- **W6 全部字节不是先在内存生成（建目录先于渲染）。** 成功与失败两条路径都把建目录挪到 `Files()` 之前。成功路径上渲染失败在 S3 不可达，检出靠失败路径（失败输出渲染不出时目录已经建了）。

### 说明有歧义、选了最自然写法的

- **C9 纵轴标签的小数换算写错**：改 `decimalsBig` 里整数部分与小数部分的分界。没有改 `pow10` 的下标，下标挪一位会在 8 位小数的标签上越界 panic。
- **C14 规整步长的取整写错**：改 `niceStepAtLeast` 里「不超过 2p 取 2p」这一档的边界。
- **S3 初始现金写成 JSON 数字**：改在 `SummaryJSON` 这个序列化入口上，键序不变。常规做法是把 `SummaryDoc.InitialCash` 改成 `json.Number`，但那要跨结构体字段的对齐空白去匹配原串。
- **S4 最大回撤取末行**：`report.SummaryFrom` 只拿得到摘要值，所以改在引擎 `result()` 里。同理，`S1`（收益率取成最大回撤）改在 report 的序列化处，`QS-Q37` 改在引擎摘要处；`C8`（百分比多移一位）与 `QS-Q35`（少移一位）方向不同。
- **O1、O2 缺口计算漏掉尾段／中段**：改在 `internal/dataset/gaps.go` 的缺口计算函数里。RECORD 第 1000 行说原运行器只跑三个包、变异都在这三处，这两条按说明落在 dataset 包。
- **QS-Q52 横轴时间标签按别的根推算**：由标签的横坐标反推根序号（忽略缺口色带占的宽度）。`TS-T1` 是按像素位置对时间做线性插值，两者写法不同。
- **X-failed-at-minus-one**：自然写法下 `ds.Bars[:-1]` 会越界 panic，用例因 panic 失败。
- **TS-S2**：只改画信号点的 circle 分支，细刻度的 rect 分支不变；两个分支这段文本相同，所以原串从 `<circle` 起头。
- **TS-G1 与 X-lookup-env** 是同一个被禁的调用，分别写在 `report/fs.go` 与 `cmd/quay/main.go`。

### 为了能编译而一并改动的

- **C5、QS-Q08、QS-Q09**（缺口处不断开）：去掉断开判定时一并删掉 `prev`，它只剩赋值、不再读取，会报 declared and not used。
- **T6**：出错下标改成 -1 后循环变量不再使用，循环头一并改成 `for _, c`。
- **C19**：写成 `StatusForStop(StopCompleted)`；直接把那一项换成常量会让 `status` 未使用。
- **X-step-dots-dropped**：丢弃 `stepLine` 的第二个返回值，不再有 `stepDots`。
- **QS-Q37**：收益率直接取最大回撤，溢出检查照做（结果弃掉）。

### 同一组编辑的重复条目

下面这些条目的一句话说明相同，RECORD 分开计数，这里也分开定义，编辑逐字相同：

`C2` = `QS-Q02`；`C4` = `QS-Q25`；`C12` = `QS-Q15`；`P1` = `QS-Q23`；`P2` = `QS-Q20`；`QS-Q12` = `TS-F1`；`QS-Q13` = `TS-F2`；`QS-Q21` = `TS-P9`；`QS-Q24` = `X-equity-axis-no-initial`；`QS-Q30` = `T5`；`QS-Q31` = `T4`；`QS-Q32` = `T3`；`QS-Q33` = `T1`；`QS-Q66` = `X-sparse-replay`。`C5` 是 `QS-Q08` 与 `QS-Q09` 两处合在一起。

## 启动器

运行器只在能读到硬限额的组里执行构建和测试（`require_limits`：内存不超过 2 GiB、swap 为 0、任务数不超过 128）。有两个启动器，限额相同，选哪一个看机器：

| 启动器 | 做法 | 用在什么时候 |
| --- | --- | --- |
| `run_limited.sh` | `systemd-run --user --scope`，进程在 systemd scope 里 | 用户管理器正常的时候（R0-2 与 12-01 的续跑用的是它） |
| `run_docker.sh` | `docker run`，进程在 `/system.slice/docker-<id>.scope` 里 | 用户管理器的 inotify 监视配额被别的进程占满的时候 |

后一种情况的现象：`run_limited.sh` 启动后被运行器以「未验证硬资源限额」拒绝，建出的 scope 下没有 `memory.max`；用户管理器的日志是 `Failed to add control inotify watch descriptor for control group …: No space left on device`。原因是 `fs.inotify.max_user_watches`（本机 524288）被同一用户的别的进程占满。有 sudo 可以放宽（例如 `sudo sysctl -w fs.inotify.max_user_watches=1048576`）后继续用 `run_limited.sh`；没有 sudo 就用 `run_docker.sh`。会话的进程在根的 `init.scope` 里，不能靠自己往已委派的 cgroup 下迁进程（内核要求对共同祖先有写权限，那是 `root` 的 cgroup 根），所以没有第三条路。

`run_docker.sh` 的约定：

- 本地须有镜像 `golang:1.25.14-bookworm`（与宿主的 Go 同版本，自带 python3）。脚本不拉取镜像，没有就退出 2。
- 须设置 `GOCACHE` 与 `GOMODCACHE`，分别指向宿主上的 Go 缓存目录与 Go 模块缓存目录（后者就是 `go env GOMODCACHE` 的值）；`--src`、`--out`、`--work`、`--logs` 都必须是宿主上的绝对路径，不含空白（脚本只检查是不是绝对路径，不检查空白），上一级目录要存在。运行器目录（可写）、源码目录（只读）、输出目录、Go 缓存按原路径挂进容器，证据都落在宿主上。
- 源码的外部依赖由宿主的 Go 模块缓存提供：`GOMODCACHE` 只读挂到容器的 `/gomod`，运行器给 go 命令加 `-mod=readonly`。容器不联网，缓存里没有的模块取不到。（S6 起源码依赖 `coder/websocket`；这两项是 S7 加的，S4 及更早的运行没有模块缓存这一步。）
- 容器不联网（`--network none`），代理环境变量指向不可达地址；以当前用户运行；`--init` 转发信号，`--security-opt no-new-privileges`；运行器的单实例锁 `/run/user/<uid>/quay-mutation.lock` 只挂这一个文件。启动前另起一个 64 MiB 的容器取镜像内 go、compile、link、gofmt 的 sha256，证明与宿主上是同一套。
- 每次实际运行在结果文件旁留下 `<结果>.launcher.json`：启动脚本、运行器与清单的 sha256，镜像 ID 与镜像内工具链的 sha256，容器 ID、boot ID、起止时刻（UTC）、退出码、参数与容器的最终状态。同名的记录已存在时另存，不覆盖；校验与列举模式不写记录。`identity.json` 里没有启动脚本和镜像，靠这个文件区分；同一证据目录不得混用启动器。
- 启动器被打断（Ctrl-C 等）时，先停掉容器再读状态、写记录，退出码 130（挂断 129，TERM 143）；已经落盘的回执不受影响。

与 `run_limited.sh` 的两点差别：

1. 调度进程（运行器本身）也在 2 GiB 之内，不在限额之外。
2. 运行器进程被杀、被打断或 dockerd 重启时整容器退出（129、130、137 或 143），在跑的那一项没有逐项回执，其余已落盘；用相同参数加 `--resume` 会重跑它。被整容器打断过的输出不能用于合并：结果旁的启动记录记的是中断那一次的退出码，续跑的记录只能另存，合并脚本都会拒绝。要合并就换新的输出路径完整重跑。

常规的超限与 scope 相同：docker 的 scope 同样是 `OOMPolicy=continue`、`memory.oom.group=0`，某条子命令超限时被杀的是子进程，运行器把这一项记为 `resource` 并停止调度。启动记录里的 `oom_killed` 只说明容器里发生过 OOM：只有某条子命令被杀、容器照常退出时它也为真；整容器是否被杀看退出码与回执里那一项有没有留下。回执里的 `scope_memory_peak_bytes` 是整个容器的累计高水位（含页缓存），只能当作各项的上界。日志首行的「写于」是 UTC。

## 运行 S4

在证据目录里跑，不在 `tools/mutation/` 原地跑（否则会留下未忽略的 `work/`、`logs/`）。运行器只在实测具有硬限额的组里执行构建和测试：默认单路，Go 使用 `-p=1`、`GOMAXPROCS=2`，整组内存上限 2 GiB、swap 为 0、最多 128 个任务。

12-04 的定点复跑（十个编号）是在冻结快照上做的，命令如下；照做时把目录换成新的：

```bash
set -eu
quay_close_dir=$(mktemp -d out/s4-close.XXXXXX)
cp -a out/s4-resume.WqhTqt/src "$quay_close_dir/src"       # 12-01 续跑用的冻结快照
python3 -I out/s4-close.suVHbH/patch/patch_tests.py "$quay_close_dir/src"   # 只改三个测试文件，只增不删
mkdir "$quay_close_dir/runner"
cp -a tools/mutation/mutations.py tools/mutation/run_all.py tools/mutation/run_docker.sh "$quay_close_dir/runner/"
export GOCACHE="$PWD/out/s4-mutation.incYVr/go-cache"
sh "$quay_close_dir/runner/run_docker.sh" --src "$PWD/$quay_close_dir/src" \
    --only S4-J29,S4-T17,S4-T36,S4-O13,S4-O30,S4-U16,S4-T18,S4-T28,S4-O10,S4-O20 --check
sh "$quay_close_dir/runner/run_docker.sh" --src "$PWD/$quay_close_dir/src" \
    --only S4-J29,S4-T17,S4-T36,S4-O13,S4-O30,S4-U16,S4-T18,S4-T28,S4-O10,S4-O20 \
    --out "$PWD/$quay_close_dir/close-results.tsv"
```

三个补丁脚本（`patch_tests.py`、`patch_defs.py`、`patch_notes.py`）的副本留档在 `out/s4-close.suVHbH/patch/`。补丁的产物（三个测试文件的新增行与清单修订）已在仓库里，日后从仓库导出源码重跑时不必再施加；全量重跑必须带 `--out` 指到新的路径，入库的 `all-results-s4.tsv` 已存在，不另带会被拒绝。

`--check-edits` 只校验原串，可以直接指向项目根目录。`--check` 会构建、运行 vet，正式运行会先在未变异的副本上验证基线全绿。续跑用同一快照、选择器和输出，追加 `--resume`；源码、定义或 Go 环境变了就换新的输出路径。TSV 同级的 `<文件名>.checkpoint/` 保留执行身份（`identity.json`）和每次尝试的回执（`attempt-<编号十六进制>-<序号>.json`）。TSV 即使尚未生成，也会从已提交的回执重建；资源失败、超时和其它未结项再次执行，旧回执保留。局部重跑产出单独的 TSV，避免覆盖全量结果。比较两次结果时核对状态和失败用例集合，耗时按每次实测记录；「杀死它的用例」的先后次序每次可能不同（并行执行的子用例完成顺序不固定），按集合比较。

回执只保留每个子命令输出的头 24 KiB 与尾 8 KiB。失败用例很多的变异（如 `S4-T36`，218 条）在回执里是被截断的，对 `panic:`、`SIGSEGV`、`fatal error:` 的筛查因此不完整；`t36_full_output.sh` 对一份快照施加一个变异，在同样的限额与安全选项下跑完整的 `go test`，输出原样落盘：

```bash
GOCACHE="$PWD/out/s4-mutation.incYVr/go-cache" sh tools/mutation/t36_full_output.sh \
    --src "$PWD/out/s4-close.suVHbH/src" --mutations "$PWD/out/s4-close.suVHbH/runner" \
    --id S4-T36 --out "$PWD/out/s4-close.suVHbH/t36-full.log"
```

`t36_full_output.sh` 不取运行器的单实例锁，不要与变异运行同时跑：两者各占一份 2 GiB 限额，运行器在每条子命令前检查宿主可用内存，余量不足 3 GiB 时会停止调度。

S4 搬迁导致 13 个 S3 定义的原串失效，当前清单已修订位置和原串并保留原编号。新增编号在 `_add_s4_mutations` 中登记。

## S4 最终结论

- 时间 2026-12-04 10:18–10:24（北京时间），Go 1.25.14，镜像 `golang:1.25.14-bookworm`（`sha256:3b4a11519ad929d1e1d261a12cff056f0c85b735253d7d861346b9c6f8b36437`），硬限额容器，限额 `memory.max=2147483648`、`memory.swap.max=0`、`pids.max=128`。
- **351 个变异：killed 348、survived 3、invalid 0、error 0。** 存活的三个都是等价变异，后两个是入口等价：`TS-T2`（沿用 S3 的结论）、`S4-J5`、`S4-O20`。逐项结果在 `all-results-s4.tsv`（sha256 `e856b19d52e1bc1a…`），指纹与来源在 `all-results-s4.identity.json`（sha256 `f0401a9fa444aefa…`）。
- 来源：11-30 批跑 234 项、R0-2 隔离实测 2 项（J23、J24）、12-01 受限续跑 105 项、S4-5 定点复跑 10 项。沿用旧证据的条件：产品源码相同、定义逐条相同、测试只增不删（只对补丁后的快照成立）。相对批跑时的冻结清单，编辑变过的只有七个编号（J29、T17、T36、O10、O13、O30、U16）。
- 定点复跑的证据在 `out/s4-close.suVHbH/`：`close-results.tsv`、它的 `.checkpoint/`（逐项回执与 `identity.json`）、`.launcher.json`、`runner/logs/`、`run.log`、`check.log`、`t36-full.log`。基线全绿 31.9 秒；十项 killed 9、survived 1，326 秒；运行器退出 0，启动记录的 `exit_code` 为 0、`oom_killed=false`。十一份回执都没有 `panic:`、`SIGSEGV`、`fatal error:`；九项各由带 `_test.go:行号` 的断言消息杀死；O20 仍存活；OOM 事件为 0。T36 的回执被截断，另跑了一次完整输出（328934 字节、218 条 FAIL）核对，同样的标记为 0。回执里容器的累计峰值最大 600469504 字节（约 573 MiB）。

- 沿用的旧项里，完全由产品代码崩溃杀死、没有断言归因的有三项：O7、S4-O21、X-failed-at-minus-one。另有五个编号的输出里带 panic 但同时有别的用例的断言归因：C4 与 QS-Q25-price-axis-excludes-fills（同一个编辑，恐慌点在测试辅助函数 `review_test.go:884`）、O1、O2、S4-J4。

| 编号 | 首轮状态 | 处置 | 杀死它的用例（节选） |
| --- | --- | --- | --- |
| S4-J29 | error | 替换串补末尾换行 | `cmd/quay:TestFetchMessageClipAtExit`、`internal/domain:TestClipText`、`TestCleanText`、`TestFailureJSONClipsAtExit`、`TestWalkStrictPathKeyClipped`，共 13 条 |
| S4-T17 | invalid | 正确的 `errors.As` 后接恒假 | `cmd/quay:TestFetchFailureMatrix/用例/028_证书校验失败`、`TestFetchCertErrorSanitized`、`internal/source/okx:TestDownloadNoRetry/HTTP1.1/证书校验失败不重试`、`TestJudgeCertErrorByVerified`、`TestDownloadCertErrorAfterHandshake`，共 19 条 |
| S4-T36 | invalid | 空的 `tls.Config`，不认注入的根 | `cmd/quay:TestFetchBaseURLAccepted`、`TestFetchGoldenAnchor`、`TestFetchRepeatable`，`internal/source/okx:TestDownloadPages`、`TestDownloadRetryThenSuccess`，`internal/wire:TestNewClient`；29 个顶层用例，含子用例共 218 条 |
| S4-O13 | invalid | `case evidenceFailed && false:` | K03 的 081、082、083 |
| S4-O30 | invalid | `if false && s != t.statuses[0]` | `internal/source/okx:TestDownloadRetryExhausted/HTTP1.1/5xx_中途变过` 与 HTTP2 下的同一子用例 |
| S4-U16 | invalid | 去掉不再使用的 `host`；补公开入口两行与同包用例 `TestRejectURLKeepsHostGate` | 公开入口 `TestParseBaseURLRejects/https://:0`、`…/https://:`；同包 `TestRejectURLKeepsHostGate` |
| S4-T18 | survived | 补 `TestParseRetryAfterNonZeroGMT`（子进程用 `TZ` 指向自造的 TZif） | 仅 `internal/wire:TestParseRetryAfterNonZeroGMT` 一条 |
| S4-T28 | survived | 判定表加一行；新增 `TestDownloadBusinessRateLimitWithTooLongRetryAfter` | `internal/source/okx:TestDownloadBusinessRateLimitWithTooLongRetryAfter/HTTP1.1`、`…/HTTP2`、`TestJudgeStatusMatrix/业务码_50011_加_Retry-After_61_秒` |
| S4-O10 | survived | 迁到存证中断的那一句「已发出 %d 次请求」 | K03 的 081、082、083 |
| S4-O20 | survived | 登记等价（见下） | — |


三个等价：

- **TS-T2**：横轴时间标签不抽稀。相邻候选标签的横坐标递增，间距条件恒真。RECORD 标为等价，S3 的三次全量都存活。
- **S4-J5**：元素不是字符串时不校验。原预期由黄金杀死，实测入口等价：显式检查与 `DecodeString` 失败返回同一句列错误。WalkStrict 拦住 null，数组元素不会是空 token，转义字符串两边都由同一解码器处理（RECORD 2026-12-01 三席复核）。
- **S4-O20**：清单外的原因码也写 failure.json。只对 `fetchRun.fail` 等价：`fail` 的第一句 `internalized` 对同一个错误值取链上第一个 Fault，非内部错误且（用法类或原因码不在封闭清单）时换成内部错误；其后补前缀、截断的分支都保留 Kind 与 Reason，所以判定处「非内部错误」必含「原因码在清单内」。前提：fetch 的失败出口都经 `fail`（okx 与 VoyageFeed 共用），`internalized` 仍是第一句，错误链里没有实现 `As` 的类型。守着前提的用例是 `cmd/quay` 的 `TestFetchFailureMatrix/用例/090_内部错误·原因码不在封闭清单内`（去掉 `internalized` 的清单分支后它报「退出码应是 4: 3」）与 `TestFailureJSON`。任一前提变化须重新论证。

边界：351 项只覆盖 S3、S4 代码的冻结快照；S5 的 VoyageFeed 适配器与 S6 的实时部分没有变异。`internalized` 没有专属变异（上面那个实验是手工做的）。

## S7：在最终快照上重跑 378 项

S7 不改录制、回放与引擎的行为，只补文档、帮助文字、几处测试断言和本目录的工具。结案用的是最终快照上的一次全量重跑，共 378 项，出自两个运行器：

| 来源 | 条数 | 运行器 | 说明 |
| --- | ---: | --- | --- |
| `mutations.py` | 352 | `run_all.py`，经 `run_docker.sh` | S4 的 351 项加 S7 新增的 `S7-internalized` |
| `mutations-s6.json` | 26 | `tools/acceptance/run.py mutate` | S6 的 26 项；`M25` 记「不适用」 |

`mutations-s6.json` 是 S6 的证据运行器产出的定义文件，原样入库（sha256 `73cec37d6a5c3258fdf968abfb52f81fc7468053ec18b4ee0658a8ba83636a08`），内容与逐条的 `definition_sha256` 都没变：每条带 `id`、`title`、`path`、`old`、`new`、`source` 与 `definition_sha256`，M12、M18 另带 `original_old`、`original_new`。验收运行器从冻结快照里读它，核对条数是 26、逐条重算指纹，不对就退出。

相对 S4 收口时的清单，S7 改了三条定义、加了一条：

- **C10、O4、O5**：`utcSecond` 在 S6 改成了多行并支持毫秒，三条的原串跟着改到函数签名加 `t := time.UnixMilli(ms).UTC()` 这一行（`axisLabel` 里也有同样的 `t := …UTC()`，带上签名才唯一），意图不变。定义指纹随之变化；`all-results-s4.tsv` 与它的 identity 文件原样保留，记的是当时的结果。
- **S7-internalized**（遗留清单第 20 条）：`internalized` 不把清单外原因码换成内部错误。S4-O20 之所以等价，正是因为入口有这一步。

做法与「运行 S4」相同，另有三点：

1. `tools/` 在冻结范围之内。先把本目录整个复制到证据目录（`<证据目录>/mutation/`），从副本运行；收尾把结果表、它旁边的 `<结果表>.checkpoint/identity.json` 与 `<结果表>.launcher.json` 拷回本目录。
2. 源码用证据目录里的冻结快照 `<证据目录>/source`（由 `tools/acceptance/run.py freeze` 生成），不用仓库的工作区。
3. `run_docker.sh` 与 `t36_full_output.sh` 现在必填 `GOMODCACHE`，`run_all.py` 给 go 命令加了 `-mod=readonly`（见「启动器」）。

```bash
set -eu
export GOTOOLCHAIN=local GOMAXPROCS=2
final=$(mktemp -d out/s7-final.XXXXXX)
cp -a tools/mutation "$final/mutation"
cp -p tools/acceptance/*.py "$final/"
python3 -B "$final/run.py" freeze
export GOMODCACHE=$(go env GOMODCACHE) GOCACHE="$PWD/$final/go-cache"
mkdir "$PWD/$final/go-cache"
sh "$final/mutation/run_docker.sh" --src "$PWD/$final/source" --check    # 只校验：原串恰好一次、gofmt、build、vet
sh "$final/mutation/run_docker.sh" --src "$PWD/$final/source" --out "$PWD/$final/all-results-s7.tsv"
```

约定：一次全量、按清单顺序，`--out` 指到新的路径（入库的 `all-results-s4.tsv` 已存在，不另带 `--out` 会被拒绝）；不分段跑进同一张表，不经 `merge_results.py`。结案表给每项标明出自哪个运行器。预期之外的存活先定性，确属等价须经评审后才记等价；`timeout`、`error`、`resource` 都不算检出。

## 合并

定点复跑须由 `run_docker.sh` 启动，合并脚本会把启动记录里的脚本指纹与仓库里的 `run_docker.sh` 比对。在仓库根目录执行：

```bash
python3 -I -B tools/mutation/merge_results.py \
    --accepted out/s4-resume.WqhTqt/accepted.tsv --results out/s4-resume.WqhTqt/results.tsv \
    --close out/s4-close.suVHbH/close-results.tsv \
    --mutations tools/mutation/mutations.py \
    --frozen-mutations out/s4-resume.WqhTqt/runner/mutations.py \
    --batch-mutations out/s4-mutation.incYVr/runner/mutations.py \
    --runner tools/mutation/run_all.py --runner-resume out/s4-resume.WqhTqt/runner/run_all.py \
    --src-batch out/s4-mutation.incYVr/src --src-r0 out/r0-isolation.5Tsiv2/src \
    --src-resume out/s4-resume.WqhTqt/src --src-close out/s4-close.suVHbH/src \
    --identity-resume out/s4-resume.WqhTqt/results.tsv.checkpoint/identity.json \
    --identity-close out/s4-close.suVHbH/close-results.tsv.checkpoint/identity.json \
    --launcher-close out/s4-close.suVHbH/close-results.tsv.launcher.json \
    --out tools/mutation/all-results-s4.tsv
```

证据路径一律写成相对仓库根的路径：脚本按自身所在位置推仓库根（脚本文件的上三级父目录），并且只肯在仓库的 `tools/mutation/` 下运行，挪到别处就退出。相对与绝对的参数写法得到同一张表。任一断言不满足就退出 1、不写文件；目标已存在也退出 1。断言包括：两份旧证据 236 与 115 项不相交、并集等于清单；十项恰为那十个编号；沿用的 341 项定义与冻结清单逐条相同，批跑来源的 234 项与 11-30 批跑时的清单逐条相同；三组源码的关系（11-30 的快照与 R0 快照只差 R0-1 的夹具；补丁后的快照与续跑快照只差三个测试文件且只增不删）；十项回执无 panic、九项有断言消息、O20 仍存活、基线全绿；表里的状态与归因等于回执里的记录（十项各只有一次尝试；115 项取最后一次尝试）；限额与选择器；计数 348／3／0／0；存活恰为三个等价条目；每个 killed 都有归因；证据路径都在 `out/` 下、相对仓库根；证据用的运行器与清单等于仓库里的文件；启动记录对应一次实际运行、结果旁只有它一份、其中的脚本指纹等于仓库里的 `run_docker.sh`、镜像内工具链的指纹恰为 go、compile、link、gofmt 四项且等于宿主上的同名文件（宿主升级 Go 之后这条会失败，须重新核对镜像）。先在证据目录里核对 sha256 与计数并写进 RECORD，再生成入库的两份文件，两次的输出逐字节相同。

## all-results-s4.tsv 各列

| 列 | 含义 |
| --- | --- |
| 编号、提出方、主题、文件、状态、杀死它的用例、耗时秒 | 运行器输出的七列，逐字照抄 |
| 来源 | 四组之一，前缀是合并命令的输入参数名（`--accepted`、`--results`、`--close`，见「合并」），括号里是来源与项数：`accepted（11-30 批跑 234 项）`、`accepted（R0-2 隔离实测 2 项）`、`results（12-01 受限续跑 115 项）`、`close（S4-5 定点复跑 10 项）` |
| 原状态 | 定点复跑的十项在首轮的状态；其余与状态相同 |
| 定义指纹 | 该编号在当前清单里的编辑的 sha256 前 16 位 |
| 源码组 | `236`、`236-r0`、`115`、`10`；对应的源码目录与指纹见 identity 文件的 `source_groups` |
| 等价说明 | 三个等价条目的依据；其余为空 |
| 证据路径 | 原始结果的 TSV 或回执目录，相对仓库根，都在 `out/` 下，不入库 |

## 重建过程

- 全程只读取项目目录里的文件，并对它执行过 `git archive c494efd`、`git log`、`git status`；`go` 命令只在 `/tmp/quay-mutation-rebuild/` 下的副本里跑。
- 定义分 6 批写入，每批写完立即 `--check`。定义阶段由 `--check` 与自查共改正 12 处写错，分布在 10 个定义里（原串写错、编译不过、替换串不是 gofmt 结果），都是定义本身的问题，不涉及判定结果。
- 全量共跑完三次：首次 673 秒，177 杀死、3 存活（`C1`、`C3`、`TS-T2`）；修正 `C1`、`C3` 后 671 秒，179 杀死、1 存活；随后把运行器改成边读边截断输出（有一条日志有 768MB）并用最终版重跑，637 秒，179 杀死、1 存活。`all-results.tsv` 出自最后一次。其间有一次全量在开跑约两分钟后为改运行器被中止，遗留的副本已清理。

## 仓库里的持久副本（2026-11-26）

`/tmp` 在 2026-11-26 被系统清理过一次，上一版运行器因此丢失。所以定义与运行器另存一份在项目的 `tools/mutation/`，
随本地 git 提交保存：`mutations.py`、`run_all.py`、`all-results.tsv`（在 `c494efd` 上的逐条结果）与本说明。
`src/` 与 `logs/` 不入库：源码用 `git archive <提交> | tar -x -C <目录>` 导出后交给 `QUAY_MUT_SRC`，日志每次运行重新生成。
S4 起在这个目录上继续加新的变异；原串随代码变动而失效的条目，在 S4-5 统一修订并记入 RECORD。

S4 收口后入库的还有 `run_limited.sh`、`run_docker.sh`、`merge_results.py`、`t36_full_output.sh`、`all-results-s4.tsv` 与 `all-results-s4.identity.json`（2026-12-04）。原始的 TSV、日志与回执体量大，留在被忽略的 `out/` 下：11-30 批跑在 `out/s4-mutation.incYVr/`，R0-2 隔离实测在 `out/r0-isolation.5Tsiv2/`，12-01 受限续跑在 `out/s4-resume.WqhTqt/`，S4-5 定点复跑在 `out/s4-close.suVHbH/`。
