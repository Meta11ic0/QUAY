# quay 验收工具

六个脚本，只用 Python 3 的标准库。前五个来自 S6-4 的线上验收（当时的原件与证据在 `out/_s6-accept-tools/`、`out/s6-accept.X2PVKj/`，不入库），`run.py` 由 S6 版改出；S7 修订后入库。这里只收脚本和本说明：不收证据，没有 `.go` 文件，也没有 Go 探针，项目仍是 13 个包。

## 先复制到证据目录再运行

`tools/` 在冻结范围之内，不能在里面留下运行产物。除了 `check.py` 只往证据目录写，其余脚本都往脚本所在目录写东西，所以一律从证据目录里的副本运行：

```bash
set -eu
final=$(mktemp -d out/s7-final.XXXXXX)
cp -p tools/acceptance/*.py "$final/"
cp -a tools/mutation "$final/mutation"      # 变异运行器同样从副本运行，见 ../mutation/README.md
python3 -B "$final/run.py" freeze
```

`run.py` 与 `selftest.py` 会检查自己的位置，在 `tools/acceptance/` 下运行直接退出。Python 一律带 `-B`，不写字节码缓存。

## 脚本一览

| 脚本 | 用途 | sha256 |
| --- | --- | --- |
| `run.py` | 验收运行器（S7 版）：冻结快照，在硬限额、不联网的容器里跑六个阶段与 S6 的 26 项变异 | `d362ae7d2826685490aa949fe27f487078f81773ca9bf33766ed284a055dc714` |
| `check.py` | 核对一份线上录制的证据：十二节判据，含金额重算与报告订单表 | `68f4bffa77debd1fd4112b2cdbde00c3f4dbf6f8738ba40bf19c54c0fd4e4e60` |
| `selftest.py` | `check.py` 的离线自测 | `56973f6eed3bf7a22d14270cb6610c8d5645eb80440f28f1dc00c3fd187f64d4` |
| `pack.py` | 给证据目录生成 `SHA256SUMS`，打包、解包再核对 | `f126db11bbdb36f0fe0ab817d32b0e2a87d1b0db531265fe330ae0b79fd9dd1a` |
| `preflight.py` | S6-4 录制前的环境自检（只留档，见「只留档的两个脚本」） | `8f7f0aa347069f17bb232e4075ebb2dcbdbfbf37e1a2048737c8cffc810c6498` |
| `launch.py` | S6-4 线上录制的启动器（只留档，见「只留档的两个脚本」） | `aab1e90f8ec6f8a41860aedd5750579f8e4c49a755010356cb64bb17ad06655d` |

## run.py：验收运行器（S7 版）

用法（从证据目录运行，上两级是仓库根）：

```bash
export GOMODCACHE=$(go env GOMODCACHE)      # 宿主的 Go 模块缓存，只读挂进容器；不给就用 go env 的值
python3 -B run.py freeze                    # 把仓库里的白名单文件复制到 source/，逐文件记指纹
python3 -B run.py check                     # 六个阶段，全过才写 check-passed.json
python3 -B run.py mutate                    # 用冻结快照里的 tools/mutation/mutations-s6.json 跑 S6 的 26 项
```

- `freeze`：复制 `go.mod`、`go.sum`、`cmd/`、`internal/`、`testdata/`、`tools/`，拒绝软链，跳过 `__pycache__` 与 `.pyc`；指纹写在 `source-sha256.json`，HEAD、未提交的路径、boot ID 与开始时刻写在 `source-identity.json`。`source/` 已存在时拒绝覆盖。
- `check`：六个阶段，每个阶段一个容器。

  | 阶段 | 命令 | 外层超时（秒） |
  | --- | --- | ---: |
  | `build` | `go build -p=1 -o /work/quay ./cmd/quay` | 480 |
  | `format` | `gofmt -l cmd internal`（有输出即失败） | 480 |
  | `vet` | `go vet -p=1 ./...` | 480 |
  | `tests` | `go test -p=1 -count=1 -timeout=120s ./...` | 480 |
  | `race` | `go test -p=1 -race -count=1 -timeout=1200s ./...` | 1500 |
  | `modules` | `go mod verify` | 480 |

  容器的限额：内存 2 GiB、swap 0、最多 128 个任务、不联网、以当前用户运行；限额从 `docker inspect` 读回并断言。`check` 前后各核对一遍冻结源码的指纹，通过后写 `check-passed.json`（源码指纹与容器里构建的二进制 `quay` 的指纹）。
- `mutate`：先核对未变异基线属于当前源码，再从**冻结快照**里读 `tools/mutation/mutations-s6.json`，核对条数是 26、逐条重算 `definition_sha256`，不对就退出。每个变异复制一份快照、施加、依次跑 build、vet、test 三个容器阶段；状态有 `killed`、`crash`、`survived`、`invalid_*`、`timeout`、`resource`、`unattributed`，`M25` 记 `not_applicable`。遇 `resource` 或 `timeout` 停止调度。
- 每个阶段的 `<阶段>/result.json` 记完整命令、退出码、用时、是否超时、外层超时值 `outer_timeout`、容器的内存峰值 `memory_peak_bytes`、是否被 OOM 杀、超时后 `docker kill` 的出错信息 `kill_error` 与容器是否删掉。因超时被杀的阶段可以没有内存峰值；其余阶段取不到峰值算失败。容器的收尾（读状态、删除、写记录）放在 `finally` 里。
- 动手之前先自检：运行器的位置不对、在 `tools/acceptance` 下运行、证据目录是仓库根、宿主可用内存不足 3 GiB，都直接退出。

与 S6 版（`out/s64-final.ni1M5I/run.py`）的差别：阶段由七个并成六个（竞态检测改为对全部包跑一遍 `-race -count=1`，不再分三遍与其余包两段）；记录外层超时、内存峰值与 `docker kill` 的出错信息，超时后的收尾放进 `finally`，kill 失败算该阶段失败；S6 的变异定义改从冻结快照里的 JSON 读取并核对指纹，不再从 `out/` 下的评审脚本用语法树提取；模块缓存的路径不再写死，由 `GOMODCACHE` 给定；加了位置与内存的自检。

## check.py：核对一份线上录制的证据

```bash
python3 -B check.py <证据目录>
```

退出码：0 通过，1 不通过，2 表示没有核对（证据目录已打包、带 `SHA256SUMS` 时拒绝运行，要复核先复制一份）。结论写在 `check.txt` 与 `check.json`；每次运行先删掉旧的结论，中途没跑完不会留下旧的「通过」。

读取 `launch.py` 留下的文件与 `paper/`。`replay-1`、`replay-2` 还不存在时，用仓库里的 `bin/quay` 回放两次（不显式给 `--config`，回放默认取父目录的 `run.json`），并把所用二进制的指纹记进结论；已存在时只读取。

十二节判据：退出码与状态、清单与 `bars.csv`、时间断言、`raw/`、stderr 的进度行、回放两次、`run.json`、实窗与结构对应、订单与成交的时序、金额重算、报告的订单表、订单结果的类别。条目分四类：

- **硬判据**：不满足即不通过。
- **空过**：判据成立，但这次运行里没有它管的对象（没有成交、没有拒单……），不算检验到。末行写明「硬判据 N 条（其中空过 K 条），失败 M 条」。
- **标注**、**记录**：只列出，不影响退出码。

金额重算按 DESIGN 5.1 第 3–5 步与 5.2 的表，用整数独立重算订单、成交、净值与摘要，和 `paper/` 的账本逐字段比较，不 import quay 的任何代码。策略什么时候发信号不重算：订单的集合与目标取自 `signals.csv` 里 `result=accepted` 的行，期末待执行订单的终态按摘要的 `status` 推。重算走过的每个类别（买入成交、卖出成交、六种拒单原因、零量跳过、期末未成交、回撤大于 0 的行、持仓不为 0 的行）各记一行：有实例的是硬判据，没有的记空过。

报告的订单表用 `html.parser` 读 `report.html`「订单」标题下的 `<table id="orders">`，与 `orders.csv`、`fills.csv` 逐格比较，表头里的单位取自清单；两个时刻格解析成毫秒再比。`orders.csv` 零行时，只有报告里是固定的一句「本次运行没有进入待执行席位的信号。」才记空过；找不到表又没有这句、行数或内容对不上，都判不通过。`paper/` 与 `replay-1/` 两份报告各对自己的账本核对。

## selftest.py：check.py 的离线自测

```bash
python3 -B selftest.py            # 从证据目录的副本运行；需要仓库里的 bin/quay
```

结果写在脚本旁边的 `selftest/summary.txt`，退出码 0 表示全部符合预期。已有的 `selftest/` 只在带着自测写的标记（`.quay-selftest`）时才清掉，别的不碰。两层：

1. **端到端**。十种合成行情各造一份证据目录，账本由 `bin/quay` 回放得到（引擎输出是真的），录制文件、stdout、stderr、起止时刻按实现拼出来；逐个跑 `check.py`，正例应通过，指定的判据要么记成空过、要么写明检验到。另造 35 份被改坏的证据，确认 `check.py` 判不通过、并且是指定的判据拦住的；其中几份把 `paper/` 与两个回放目录里的同一份账本改成一样，`cmp` 与 `diff` 都看不出，只有金额重算能拦。
2. **重算函数**。直接调用 `check.py` 的 `recalc_run`：对上面十种行情核对账本，不符应为 0；对四种专门造的样本（零量跳过、`below_min_order`、`price_zero`、`notional_zero`）核对账本，并确认指定的类别检验到；再改坏 14 份账本，确认报出不符。

四种专门样本由脚本自己生成：手写一个 `time_mode=historical-close` 的数据集和外部信号文件，用 `bin/quay` 跑出账本。只能这样造，因为外部信号只能配这种数据集，而内置策略的配置校验不允许目标仓位小于最小下单量。脚本不读 `out/` 下不入库的文件，换一台机器也能跑。

## pack.py：给证据目录打包

```bash
python3 -B pack.py <证据目录>
```

证据目录须直接位于项目的 `out/` 下。在目录里生成 `SHA256SUMS`（全部文件，相对路径，按路径排序，不含它自己），把整个目录打成 `out/<目录名>.tar`，tar 的指纹写在旁边的 `.tar.sha256`；再把 tar 解到临时目录，用 `sha256sum -c` 重算清单，各步退出码写在 `out/<目录名>.pack.json`。tar 或指纹文件已存在时不覆盖。

## 只留档的两个脚本

`preflight.py` 与 `launch.py` 是 S6-4 做线上录制时用的，S7 没有重新做线上验收，原样入库只为留档。它们在 `tools/acceptance/` 下**不能直接运行**：

- `preflight.py` 要用脚本旁边的 `seatproxy/`（一个 Go 探针的源码与可执行文件）判断代理解析，这个目录没有入库，脚本会因找不到 `seatproxy/main.go` 出错。
- `launch.py` 启动真实的 `quay paper`，连 OKX 的 WebSocket，只能在线上验收时由人启动。

用法写在各自的文档串里。

## 宿主路径与不宜外发的内容

- **`preflight.py` 的输出（`preflight-<标签>.txt` 与 `.json`）里有进程的命令行与宿主路径**：它用 `pgrep -af` 记下残留的 `quay paper`、`timeout` 进程的完整命令行，还记 `bin/quay` 的绝对路径、内核版本、boot ID、git 的 HEAD 与工作区状态、`timedatectl` 的输出。代理环境变量只记变量名、是否设置和打码后的值；`NO_PROXY`、`no_proxy` 只记长度，不抄全文。
- **`run.py` 用到宿主路径**：证据目录、仓库根的 `go.mod`、Go 模块缓存都按宿主上的绝对路径挂进容器，`result.json` 的 `command`、`source-identity.json`、`mutation-definitions-source.json` 里记着这些路径。S6 版把模块缓存写死在一台机器的路径上，S7 版改由 `GOMODCACHE` 给定。
- `check.py` 的「记录」行、`selftest.py` 的摘要、`pack.py` 的结果里也有证据目录与 `bin/quay` 的绝对路径。

证据外发或另存副本之前，先按这几点过一遍。

## 证据目录里的几个名字

- `source/`：`run.py freeze` 冻结的快照，指纹在 `source-sha256.json`。S7 的所有验收都对着这一份快照与由它构建的二进制。
- `accept-copy/`：S6-4 线上验收的整个证据目录（`out/s6-accept.X2PVKj/`）的副本，用来让最终二进制回放线上录下来的那六根行情。副本里删掉了 `SHA256SUMS` 与当时回放的 `replay-1`、`replay-2`（连同各自的 `.exitcode`、`.stdout`、`.stderr`），由 `check.py` 用最终二进制重新回放；其余文件与原件逐字节相同。它只是一份副本，原件不动。
- `SHA256SUMS`：由 `pack.py` 生成，关闭前用 `sha256sum -c` 核对。
