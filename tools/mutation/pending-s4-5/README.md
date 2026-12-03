# S4-5 十项异常收尾：待评审的材料（尚未实施）

这里保存 2026-12-03 为 S4-5 准备的脚本与文字草稿。**评审还在第二轮，没有落到工作区**：产品代码、测试、变异清单、运行器都没动。恢复时先读 `RECORD.md` 的「S4-5 第二轮评审与进度保存」一节与 `PLAN.md` 的「当前接手点」。

| 文件 | 用途 | 施加到 |
| --- | --- | --- |
| `patch_tests.py` | 测试补丁，三个文件、七处，只增不删 | 仓库根目录（七处原串在工作区上各恰好一次） |
| `patch_defs.py` | 变异清单的六处定义修正 | `tools/mutation/mutations.py` |
| `patch_notes.py` | 变异清单的五处说明文字修订 | `tools/mutation/mutations.py`，在 `patch_defs.py` 之后 |
| `run_docker.sh` | 硬限额容器的启动器，与 `run_limited.sh` 并存 | `tools/mutation/` |
| `merge_results.py` | 带断言的合并脚本，生成 `all-results-s4.tsv` 与同名 identity 文件 | `tools/mutation/`；它按「脚本上一级的上一级是仓库根」把证据路径写成相对路径，放在本目录里只是为了保存，不要在这里运行 |
| `drafts/PLAN-changes.md` | 实施时要落到 `PLAN.md` 的改动 | `PLAN.md` |
| `drafts/README-sections.md` | 实施时要新增或订正的段落 | `tools/mutation/README.md` |

三个补丁脚本都是每处原串必须恰好出现一次，否则退出 1、不写文件；用法见各文件开头的说明。

预演证据在被忽略的 `out/` 下：`out/s45-probe.f4JlXT/`（第一版探针与 `v2/`）、`out/s45-probe-v2.w4913D/`（修订版的十项预演）、`out/s45-probe-v3.VJfjwQ/`（定稿脚本加 T18）。这些结果只算预演，正式证据要在评审收敛后于新的证据目录重跑。

评审收敛后：把上面的脚本施加或复制到正式位置，删掉本目录。
