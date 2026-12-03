# tools/mutation/README.md 要新增或订正的段落（草稿，待第二轮确认后合成）

数字、指纹与路径以正式复跑为准；`<…>` 是实施时填的占位。

## 订正三处

- 目录内容表：删去不存在的 `src/`、`logs/`、`SHA256SUMS`；加入 `run_limited.sh`、`run_docker.sh`、`merge_results.py`、`all-results-s4.tsv`、`all-results-s4.identity.json`。`src/` 与 `logs/` 每次运行在证据目录里重新生成，不入库。
- 「其他约定」第一条：并行度上限是 1（原先写 4）。
- 状态的取值加 `resource`（cgroup 里出现 OOM 或子命令被 SIGKILL，运行器停止调度）。

## 启动器（新增）

运行器只在能读到硬限额的组里执行构建和测试（`require_limits`：内存不超过 2 GiB、swap 为 0、任务数不超过 128）。有两个启动器，限额相同，选哪一个看机器：

| 启动器 | 做法 | 用在什么时候 |
| --- | --- | --- |
| `run_limited.sh` | `systemd-run --user --scope`，进程在 systemd scope 里 | 用户管理器正常的时候（R0-2 与 12-01 的续跑用的是它） |
| `run_docker.sh` | `docker run`，进程在 `/system.slice/docker-<id>.scope` 里 | 用户管理器的 inotify 监视配额被别的进程占满的时候 |

后一种情况的现象：`run_limited.sh` 启动后被运行器以「未验证硬资源限额」拒绝，建出的 scope 下没有 `memory.max`；用户管理器的日志是 `Failed to add control inotify watch descriptor for control group …: No space left on device`。原因是 `fs.inotify.max_user_watches`（本机 524288）被同一用户的别的进程占满。有 sudo 可以放宽（例如 `sudo sysctl -w fs.inotify.max_user_watches=1048576`）后继续用 `run_limited.sh`；没有 sudo 就用 `run_docker.sh`。本会话的进程在根的 `init.scope` 里，不能靠自己往已委派的 cgroup 下迁进程（内核要求对共同祖先有写权限，那是 `root` 的 cgroup 根），所以没有第三条路。

`run_docker.sh` 的约定：

- 本地须有镜像 `golang:1.25.14-bookworm`（与宿主的 Go 同版本，自带 python3）。脚本不拉取镜像，没有就退出 2。
- 须设置 `GOCACHE`，指向宿主上的一个目录；`--src`、`--out`、`--work`、`--logs` 都必须是宿主上的绝对路径，上一级目录要存在。运行器目录、源码目录（只读）、输出目录与 Go 缓存按原路径挂进容器，证据都落在宿主上。
- 源码快照不能有外部依赖：容器不联网，模块缓存是空的。
- 容器不联网（`--network none`），代理环境变量指向不可达地址；以当前用户运行；`--init` 转发信号，`--security-opt no-new-privileges`；运行器的单实例锁 `/run/user/<uid>/quay-mutation.lock` 只挂这一个文件。
- 每次运行在结果文件旁留下 `<结果>.launcher.json`：启动脚本、运行器与清单的 sha256，镜像 ID 与镜像内 go、compile、link、gofmt 的 sha256，容器 ID、boot ID、起止时刻（UTC）、退出码与容器的最终状态。`identity.json` 里没有启动脚本和镜像，靠这个文件区分；同一证据目录不得混用启动器。

与 `run_limited.sh` 的两点差别：

1. 调度进程（运行器本身）也在 2 GiB 之内，不在限额之外。
2. 运行器进程被杀或 dockerd 重启时整容器退出（137 或 143），在跑的那一项没有逐项回执，其余已落盘；用相同参数加 `--resume` 会重跑它。

常规的超限与 scope 相同：docker 的 scope 同样是 `OOMPolicy=continue`、`memory.oom.group=0`，某条子命令超限时被杀的是子进程，运行器把这一项记为 `resource` 并停止调度。回执里的 `scope_memory_peak_bytes` 是整个容器的累计高水位（含页缓存），只能当作各项的上界。日志首行的「写于」是 UTC。

## 运行 S4（订正）

在证据目录里跑，不在 `tools/mutation/` 原地跑（否则会留下未忽略的 `work/`、`logs/`）：

```bash
set -eu
quay_close_dir=$(mktemp -d out/s4-close.XXXXXX)
cp -a out/s4-resume.WqhTqt/src "$quay_close_dir/src"   # 冻结快照
# 在它上面施加测试补丁（见「S4 最终结论」），然后：
mkdir "$quay_close_dir/runner"
cp -a tools/mutation/mutations.py tools/mutation/run_all.py tools/mutation/run_docker.sh "$quay_close_dir/runner/"
export GOCACHE="$PWD/out/s4-mutation.incYVr/go-cache"
sh "$quay_close_dir/runner/run_docker.sh" --src "$PWD/$quay_close_dir/src" \
    --only S4-J29,S4-T17,S4-T36,S4-O13,S4-O30,S4-U16,S4-T18,S4-T28,S4-O10,S4-O20 \
    --out "$PWD/$quay_close_dir/close-results.tsv"
```

`--check-edits` 只校验原串，可以直接指向项目根目录。`--check` 会构建、运行 vet，正式运行会先验证未变异的基线。续跑用同一快照、选择器和输出，追加 `--resume`；源码、定义或 Go 环境变了就换新的输出路径。局部重跑产出单独的 TSV。

## S4 最终结论（新增）

- 时间 2026-12-03，Go 1.25.14，镜像 `golang:1.25.14-bookworm`（`<镜像 ID>`），硬限额容器，限额 `memory.max=2147483648`、`memory.swap.max=0`、`pids.max=128`。
- **351 个变异：killed 348、survived 3、invalid 0、error 0。** 存活的三个都是入口等价：`TS-T2`（沿用 S3 的结论）、`S4-J5`、`S4-O20`。逐项结果在 `all-results-s4.tsv`，指纹与来源在 `all-results-s4.identity.json`。
- 来源：11-30 批跑 234 项、R0-2 隔离实测 2 项（J23、J24）、12-01 受限续跑 105 项、S4-5 定点复跑 10 项。沿用旧证据的条件：产品源码相同、定义逐条相同、测试只增不删。相对批跑时的冻结清单，编辑变过的只有七个编号（J29、T17、T36、O10、O13、O30、U16）。
- 定点复跑的十项在 `out/s4-close.<后缀>/`，证据有 `close-results.tsv`、它的 `.checkpoint/`（逐项回执与 `identity.json`）、`.launcher.json`、`runner/logs/`。十份回执加基线都没有 `panic:`、`SIGSEGV`、`fatal error:`；九项各由带 `_test.go:行号` 的断言消息杀死；O20 仍存活；OOM 事件为 0；运行器退出 0。累计峰值 `<N>` MiB。

| 编号 | 首轮状态 | 处置 | 杀死它的用例（节选） |
| --- | --- | --- | --- |
| S4-J29 | error | 替换串补末尾换行 | `<…>` |
| S4-T17 | invalid | 正确的 `errors.As` 后接恒假 | `<…>` |
| S4-T36 | invalid | 空的 `tls.Config`，不认注入的根 | `<…>` |
| S4-O13 | invalid | `case evidenceFailed && false:` | `<…>` |
| S4-O30 | invalid | `if false && s != t.statuses[0]` | `<…>` |
| S4-U16 | invalid | 去掉不再使用的 `host`；补公开入口两行与同包用例 `TestRejectURLKeepsHostGate` | `<…>` |
| S4-T18 | survived | 补 `TestParseRetryAfterNonZeroGMT`（子进程用 `TZ` 指向自造的 TZif） | 仅此一条 |
| S4-T28 | survived | 判定表加一行；新增 `TestDownloadBusinessRateLimitWithTooLongRetryAfter` | `<…>` |
| S4-O10 | survived | 迁到存证中断的那一句「已发出 %d 次请求」 | K03 的 081、082、083 |
| S4-O20 | survived | 登记等价（见下） | — |

三个等价：

- **TS-T2**：横轴时间标签不抽稀。相邻候选标签的横坐标递增，间距条件恒真。RECORD 标为等价，S3 的三次全量都存活。
- **S4-J5**：元素不是字符串时不校验。显式检查与 `DecodeString` 失败返回同一句列错误：WalkStrict 拦住 null，数组元素不会是空 token，转义字符串两边都由同一解码器处理（RECORD 2026-12-01 三席复核）。
- **S4-O20**：清单外的原因码也写 failure.json。只对 `fetchRun.fail` 等价：`fail` 的第一句 `internalized` 对同一个错误值取链上第一个 Fault，非内部错误且（用法类或原因码不在封闭清单）时换成内部错误；其后补前缀、截断的分支都保留 Kind 与 Reason，所以判定处「非内部错误」必含「原因码在清单内」。前提：fetch 的失败出口都经 `fail`（okx 与 VoyageFeed 共用），`internalized` 仍是第一句，错误链里没有实现 `As` 的类型。守着前提的用例是 `cmd/quay` 的 `TestFetchFailureMatrix/用例/090_内部错误·原因码不在封闭清单内`（去掉 `internalized` 的清单分支后它报「退出码应是 4: 3」）与 `TestFailureJSON`。任一前提变化须重新论证。

边界：351 项只覆盖 S3、S4 代码的冻结快照；S5 的 VoyageFeed 适配器与 S6 的实时部分没有变异。`internalized` 没有专属变异（上面那个实验是手工做的）。

## 合并（新增）

```bash
python3 -I -B tools/mutation/merge_results.py \
    --accepted out/s4-resume.WqhTqt/accepted.tsv --results out/s4-resume.WqhTqt/results.tsv \
    --close out/s4-close.<后缀>/close-results.tsv \
    --mutations tools/mutation/mutations.py --frozen-mutations out/s4-resume.WqhTqt/runner/mutations.py \
    --runner tools/mutation/run_all.py --runner-resume out/s4-resume.WqhTqt/runner/run_all.py \
    --src-batch out/s4-mutation.incYVr/src --src-r0 out/r0-isolation.5Tsiv2/src \
    --src-resume out/s4-resume.WqhTqt/src --src-close out/s4-close.<后缀>/src \
    --identity-resume out/s4-resume.WqhTqt/results.tsv.checkpoint/identity.json \
    --identity-close out/s4-close.<后缀>/close-results.tsv.checkpoint/identity.json \
    --launcher-close out/s4-close.<后缀>/close-results.tsv.launcher.json \
    --out tools/mutation/all-results-s4.tsv
```

任一断言不满足就退出 1、不写文件；目标已存在也退出 1。断言包括：两份旧证据 236 与 115 项不相交、并集等于清单；十项恰为那十个编号；沿用的 341 项定义与冻结清单逐条相同；三组源码的关系（11-30 的快照与 R0 快照只差 R0-1 的夹具；补丁后的快照与续跑快照只差三个测试文件且只增不删）；十项回执无 panic、九项有断言消息、O20 仍存活、基线全绿；计数 348／3／0／0；存活恰为三个等价条目；每个 killed 都有归因；证据用的运行器与清单等于仓库里的文件。先在证据目录里核对 sha256 与计数并写进 RECORD，再生成入库的两份文件。

## all-results-s4.tsv 各列（新增）

| 列 | 含义 |
| --- | --- |
| 编号、提出方、主题、文件、状态、杀死它的用例、耗时秒 | 运行器输出的七列，逐字照抄 |
| 来源 | 四组之一：11-30 批跑、R0-2 隔离实测、12-01 受限续跑、S4-5 定点复跑 |
| 原状态 | 定点复跑的十项在首轮的状态；其余与状态相同 |
| 定义指纹 | 该编号在当前清单里的编辑的 sha256 前 16 位 |
| 源码组 | 236、236-r0、115、10；指纹见 identity 文件 |
| 等价说明 | 三个等价条目的依据；其余为空 |
| 证据路径 | 原始结果的 TSV 或回执目录，都在 `out/` 下，不入库 |

运行器全量运行的默认输出也叫 `all-results-s4.tsv`，日后跑全量必须带 `--out`，否则会因文件已存在而被拒绝。
