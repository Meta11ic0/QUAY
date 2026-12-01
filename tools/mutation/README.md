# quay 变异测试

变异清单保留 S3 的 180 个编号，并加入 171 个带 `S4-` 前缀的编号。S3 的历史结果对应本地 Git 提交 `c494efd`，在该提交上有 179 个变异被杀死，`TS-T2` 存活。当前清单已随 S4 代码更新，S3 的历史重建命令和结果见下文。

## 目录内容

| 路径 | 内容 |
| --- | --- |
| `mutations.py` | 当前 351 个变异的编号、分组、原串和替换串 |
| `run_all.py` | 运行器（Python 3，标准库） |
| `all-results.tsv` | 在 `c494efd` 上跑全量的逐条结果，180 行 |
| `all-results-s4.tsv` | S4 全量运行的结果路径，执行后生成 |
| `src/` | `c494efd` 的导出副本，运行时由 `QUAY_MUT_SRC` 指向它 |
| `logs/` | 每个变异那一次 `go test` 的输出，`<编号>.log`，只留头 24KB 与尾 8KB |
| `SHA256SUMS` | 以上全部文件的 SHA-256（不含它自己），可用 `sha256sum -c SHA256SUMS` 核对 |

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
2. 逐处校验原串在该文件里恰好出现一次并替换；改动的 `.go` 文件先 `gofmt -l` 检查、再 `gofmt -w`。当前 180 个定义的替换串本身都是 gofmt 的结果，这一步不会改动内容。
3. `GOTOOLCHAIN=local go build ./...`，再 `go vet ./...`；任一失败记为 `invalid`。
4. `GOTOOLCHAIN=local go test -count=1 ./...`。当前运行器能识别到失败用例时记为 `killed`，全部通过记为 `survived`，测试命令失败但无法定位到用例时记为 `error`。

其他约定：

- 并行度上限为 4。Go 工具链和模块解析使用 `GOPROXY=off`、`GOSUMDB=off`、`GOTOOLCHAIN=local`。HTTP 测试的网络隔离见下文。
- 全量运行前先在未变异的副本上跑一遍 build、vet、test，不全是 survived 就中止（`--no-baseline` 可跳过）。
- Go 测试自身超时记为 `timeout`。运行器另设 900 秒上限，到期按进程组终止。
- 原串找不到或不唯一、gofmt 报错时记为 `error`。这是定义有误，要改定义，不算 `invalid`。
- `--only`、`--group` 的局部重跑默认写 `partial-results.tsv`，不会覆盖 `all-results.tsv`（RECORD 第 1151 行记过一次结果文件被局部重跑覆盖的事故）。局部重跑只更新选中编号的日志，日志首行带写入时间。

## all-results.tsv 各列

| 列 | 含义 |
| --- | --- |
| 编号 | 与 RECORD 一致 |
| 提出方 | 主 Agent（首轮）／量化席／测试席／主 Agent（为开发席、测试席或量化席的意见补写） |
| 主题 | RECORD 的分组标题；175 清单之外的 5 个记为「后续新增」 |
| 文件 | 被改的源码文件，相对路径；多处用分号连接 |
| 状态 | `killed`、`survived`、`invalid`（运行器另有 `error`、`timeout`，基线里没有出现） |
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

## 运行 S4

下面的命令在项目根目录执行。源码快照包含当前工作区的实现、测试及夹具，运行器和逐条日志放在单独的目录。

```bash
set -eu
quay_mutation_dir=$(mktemp -d /tmp/quay-mutation-s4.XXXXXX)
mkdir "$quay_mutation_dir/src" "$quay_mutation_dir/runner"
cp -a go.mod cmd internal testdata "$quay_mutation_dir/src/"
if test -f go.sum; then cp -a go.sum "$quay_mutation_dir/src/"; fi
cp -a tools/mutation/mutations.py tools/mutation/run_all.py "$quay_mutation_dir/runner/"
quay_mutation_result="$PWD/tools/mutation/all-results-s4.tsv"

python3 -B "$quay_mutation_dir/runner/run_all.py" --list
python3 -B "$quay_mutation_dir/runner/run_all.py" --src "$quay_mutation_dir/src" --check-edits
cp -a tools/mutation/run_limited.sh "$quay_mutation_dir/runner/"
quay_mutation_cache="$quay_mutation_dir/go-cache"
GOCACHE="$quay_mutation_cache" sh "$quay_mutation_dir/runner/run_limited.sh" \
    --src "$quay_mutation_dir/src" --out "$quay_mutation_result"
```

运行器只在实测具有独立 cgroup 限额的 scope 中执行构建和测试。默认单路，
Go 使用 `-p=1`、`GOMAXPROCS=2`，整组内存上限 2 GiB、swap 为 0、最多 128 个任务。
资源终止和超时停止调度，逐项 TSV 替换保留已完成项。已有结果时普通启动会拒绝覆盖。续跑时使用同一冻结快照、选择器和输出，
追加 `--resume`。TSV 同级的 `<文件名>.checkpoint/` 保留执行身份和每次尝试。
TSV 即使尚未生成，也会从已提交的尝试重建。资源失败、超时和其它未结项再次执行，
旧尝试保留。选择不同编号，或修改源码、定义和 Go 环境时，使用新输出路径。

~~~bash
sh "$quay_mutation_dir/runner/run_limited.sh" --src "$quay_mutation_dir/src" --only S4-J23,S4-J24 --out "$quay_mutation_dir/selected.tsv"
sh "$quay_mutation_dir/runner/run_limited.sh" --src "$quay_mutation_dir/src" --only S4-J23,S4-J24 --out "$quay_mutation_dir/selected.tsv" --resume
~~~


`--check-edits` 只校验原串，也可以直接指向项目根目录。`--check` 会构建、运行 vet，正式全量会再次检查未变异的基线。全量完成后逐条核对存活项，以及偶发、无法定位、超时或编译失败的条目，按相同源码快照和编号重跑确认。局部重跑产出单独的 TSV，避免覆盖全量结果。比较两次结果时核对状态和失败用例集合，耗时按每次实测记录。

S4 搬迁导致 13 个 S3 定义的原串失效，当前清单已修订位置和原串并保留原编号。新增编号在 `_add_s4_mutations` 中登记。

## 重建过程

- 全程只读取项目目录里的文件，并对它执行过 `git archive c494efd`、`git log`、`git status`；`go` 命令只在 `/tmp/quay-mutation-rebuild/` 下的副本里跑。
- 定义分 6 批写入，每批写完立即 `--check`。定义阶段由 `--check` 与自查共改正 12 处写错，分布在 10 个定义里（原串写错、编译不过、替换串不是 gofmt 结果），都是定义本身的问题，不涉及判定结果。
- 全量共跑完三次：首次 673 秒，177 杀死、3 存活（`C1`、`C3`、`TS-T2`）；修正 `C1`、`C3` 后 671 秒，179 杀死、1 存活；随后把运行器改成边读边截断输出（有一条日志有 768MB）并用最终版重跑，637 秒，179 杀死、1 存活。`all-results.tsv` 出自最后一次。其间有一次全量在开跑约两分钟后为改运行器被中止，遗留的副本已清理。

## 仓库里的持久副本（2026-11-26）

`/tmp` 在 2026-11-26 被系统清理过一次，上一版运行器因此丢失。所以定义与运行器另存一份在项目的 `tools/mutation/`，
随本地 git 提交保存：`mutations.py`、`run_all.py`、`all-results.tsv`（在 `c494efd` 上的逐条结果）与本说明。
`src/` 与 `logs/` 不入库：源码用 `git archive <提交> | tar -x -C <目录>` 导出后交给 `QUAY_MUT_SRC`，日志每次运行重新生成。
S4 起在这个目录上继续加新的变异；原串随代码变动而失效的条目，在 S4-5 统一修订并记入 RECORD。
