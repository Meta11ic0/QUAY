#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""合并 S4 变异的最终结果，生成 tools/mutation/all-results-s4.tsv 与同名 identity.json。

三份来源：
  --accepted  R0-3 核对后沿用的 236 项（out/s4-resume.WqhTqt/accepted.tsv，多一列「原证据」）
  --results   12-01 受限续跑的 115 项（out/s4-resume.WqhTqt/results.tsv）
  --close     S4-5 十项的定点复跑（新证据目录；其中九项替换旧状态，O20 作等价对照）

任一断言不满足就退出 1，不写任何文件；目标文件已存在也退出 1（不覆盖）。
用法见 README「合并」一节。
"""
from __future__ import annotations

import argparse
import ast
import csv
import difflib
import hashlib
import json
import os
import sys
from pathlib import Path

# 脚本在仓库的 tools/mutation/ 下：脚本文件的上三级父目录（也就是本目录的上两级）是仓库根。
# 证据路径一律写成相对它的路径，表的指纹不随参数写法变。只肯在 tools/mutation/ 下运行：
# 同目录的 run_docker.sh 要与启动记录比对，挪到别处时在这里就停下，报错才说得清。
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent  # 顶层目录的 parent 是它自己，不会越界
if HERE != ROOT / "tools" / "mutation" or not (ROOT / "go.mod").is_file():
    raise SystemExit(f"[合并] 这个脚本要在仓库的 tools/mutation/ 下运行（现在在 {HERE}）")


def rel(path) -> str:
    path = Path(path).resolve()
    return os.path.relpath(path, ROOT)

COLS = ["编号", "提出方", "主题", "文件", "状态", "杀死它的用例", "耗时秒"]
OUT_COLS = COLS + ["来源", "原状态", "定义指纹", "源码组", "等价说明", "证据路径"]

RERUN = ["S4-J29", "S4-T17", "S4-T36", "S4-O13", "S4-O30", "S4-U16", "S4-T18", "S4-T28", "S4-O10", "S4-O20"]
EDITED = ["S4-J29", "S4-O10", "S4-O13", "S4-O30", "S4-T17", "S4-T36", "S4-U16"]
EQUIVALENT = {
    "TS-T2": "RECORD「S3 最终证据」与「等价条目」；相邻候选标签的横坐标递增，间距条件恒真",
    "S4-J5": "入口等价：WalkStrict 拦住 null，非字符串元素在 DecodeString 返回同一句列错误（RECORD 2026-12-01；README「S4 最终结论」）",
    "S4-O20": "入口等价：fail 的第一句 internalized 已把清单外原因码换成内部错误（RECORD 2026-12-03；README「S4 最终结论」）",
}
PATCHED_TESTS = [
    "internal/source/okx/client_test.go",
    "internal/source/okx/history_test.go",
    "internal/wire/wire_test.go",
]
PANIC_MARKS = ("panic:", "SIGSEGV", "fatal error:")
ASSERT_LINE = "_test.go:"
# run_docker.sh 取指纹的四个文件：镜像内路径，也是宿主上的路径（挂载与运行都按原路径）。
IMAGE_TOOLS = (
    "/usr/local/go/bin/go",
    "/usr/local/go/pkg/tool/linux_amd64/compile",
    "/usr/local/go/pkg/tool/linux_amd64/link",
    "/usr/local/go/bin/gofmt",
)


class Fail(Exception):
    pass


def check(cond: bool, message: str) -> None:
    if not cond:
        raise Fail(message)


def read_tsv(path: Path, extra: list[str]) -> list[dict]:
    with path.open(encoding="utf-8", newline="") as f:
        rows = list(csv.DictReader(f, delimiter="\t"))
    check(rows and list(rows[0].keys()) == COLS + extra, f"{path}: 列应为 {COLS + extra}，实际是 {list(rows[0].keys()) if rows else '空'}")
    ids = [r["编号"] for r in rows]
    check(len(ids) == len(set(ids)), f"{path}: 编号重复")
    return rows


def load_module(name: str, path: Path):
    import importlib.util
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return {m["id"]: m for m in module.MUTATIONS}


def edits_digest(edits) -> str:
    return hashlib.sha256(json.dumps(edits, ensure_ascii=False, sort_keys=True).encode()).hexdigest()[:16]


def file_digest(path: Path) -> str:
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def source_fingerprint(src: Path) -> tuple[str, dict[str, str]]:
    """与运行器 checkpoint_identity 相同的算法：各文件的相对路径、权限与内容哈希。"""
    files: dict[str, str] = {}
    for path in sorted(src.rglob("*")):
        check(not path.is_symlink(), f"快照不得包含符号链接：{path}")
        if path.is_file():
            files[path.relative_to(src).as_posix()] = file_digest(path)
    entries = [[rel, (src / rel).stat().st_mode & 0o777, digest] for rel, digest in files.items()]
    return hashlib.sha256(json.dumps(entries).encode()).hexdigest(), files


def code_digest(path: Path) -> str:
    """去掉模块文档字符串之后的语法树指纹：续跑用的运行器与现在的只差文档字符串。"""
    tree = ast.parse(path.read_text(encoding="utf-8"))
    if tree.body and isinstance(tree.body[0], ast.Expr) and isinstance(tree.body[0].value, ast.Constant) \
            and isinstance(tree.body[0].value.value, str):
        tree.body = tree.body[1:]
    return hashlib.sha256(ast.dump(tree).encode()).hexdigest()


def load_receipts(checkpoint: Path) -> dict[str, list[dict]]:
    """读一个结果文件的 checkpoint 目录：每个编号的全部尝试，按尝试序号。"""
    receipts: dict[str, list[dict]] = {}
    for path in sorted(checkpoint.glob("attempt-*.json")):
        receipt = json.loads(path.read_text(encoding="utf-8"))
        receipts.setdefault(receipt["id"], []).append(receipt)
    return receipts


def only_added(old: Path, new: Path) -> bool:
    a = old.read_text(encoding="utf-8").splitlines(keepends=True)
    b = new.read_text(encoding="utf-8").splitlines(keepends=True)
    return all(tag in ("equal", "insert") for tag, *_ in difflib.SequenceMatcher(None, a, b, autojunk=False).get_opcodes())


def main() -> int:
    ap = argparse.ArgumentParser(description="合并 S4 变异的最终结果（带断言，不覆盖）")
    for name in ("accepted", "results", "close", "mutations", "frozen-mutations", "batch-mutations", "runner", "runner-resume",
                 "src-batch", "src-r0", "src-resume", "src-close", "identity-resume", "identity-close", "launcher-close", "out"):
        ap.add_argument(f"--{name}", required=True)
    args = ap.parse_args()
    out = Path(args.out).resolve()
    identity_out = out.with_name(out.stem + ".identity.json")
    inputs = {name: Path(getattr(args, name)).resolve() for name in
              ("accepted", "results", "close", "mutations", "frozen_mutations", "batch_mutations", "runner", "runner_resume",
               "src_batch", "src_r0", "src_resume", "src_close", "identity_resume", "identity_close", "launcher_close")}
    try:
        check(not out.exists() and not identity_out.exists(), f"目标已存在，不覆盖：{out}")

        accepted = read_tsv(inputs["accepted"], ["原证据"])
        results = read_tsv(inputs["results"], [])
        close = read_tsv(inputs["close"], [])
        by_id = {r["编号"]: r for r in accepted + results}
        old_status = {i: r["状态"] for i, r in by_id.items()}
        close_ids = {r["编号"] for r in close}

        # 来源之间不相交，十项都出自旧证据，并集等于清单。
        check(len(accepted) == 236 and len(results) == 115, f"两份旧证据应为 236 与 115 项：{len(accepted)}、{len(results)}")
        check(not ({r["编号"] for r in accepted} & {r["编号"] for r in results}), "两份旧证据的编号相交")
        check(close_ids == set(RERUN), f"定点复跑的编号应为 {RERUN}：{sorted(close_ids)}")
        current = load_module("current", inputs["mutations"])
        frozen = load_module("frozen", inputs["frozen_mutations"])
        batch = load_module("batch", inputs["batch_mutations"])
        check(set(current) == set(frozen) == set(batch) == set(by_id), "清单的编号集合与证据的并集不同")
        check(len(current) == 351, f"清单应为 351 项：{len(current)}")
        for r in accepted + results + close:
            m = current[r["编号"]]
            files = ";".join(sorted({e[0] for e in m["edits"]}))
            check(r["提出方"] == m["proposer"] and r["主题"] == m["group"] and r["文件"] == files,
                  f"{r['编号']}: 结果行的提出方、主题或文件与清单不符")

        # 沿用旧证据的编号，定义必须与批跑时的冻结清单逐条相同。
        changed = sorted(i for i in frozen if current[i]["edits"] != frozen[i]["edits"])
        check(changed == sorted(EDITED), f"相对冻结清单编辑变过的编号应为 {sorted(EDITED)}：{changed}")
        for i, r in by_id.items():
            if i not in RERUN:
                check(current[i]["edits"] == frozen[i]["edits"], f"沿用的 {i} 定义变过")
        # 批跑来源的 234 项与 11-30 批跑时的清单逐条相同。R0-2 隔离实测的 J23、J24 用的是 R0-1 之后的定义
        # （J23 改了上限，J24 的夹具变了），它们归上一条「与冻结清单相同」约束。
        for r in accepted:
            if r["原证据"].startswith("out/r0-isolation"):
                check(r["编号"] in ("S4-J23", "S4-J24"), f"R0 隔离实测的应是 J23 与 J24：{r['编号']}")
                continue
            check(current[r["编号"]]["edits"] == batch[r["编号"]]["edits"], f"沿用的 {r['编号']} 与 11-30 批跑时的清单不同")

        # 源码：三组快照的关系，以及补丁只增不删。
        fp_batch, files_batch = source_fingerprint(inputs["src_batch"])
        fp_r0, files_r0 = source_fingerprint(inputs["src_r0"])
        fp_resume, files_resume = source_fingerprint(inputs["src_resume"])
        fp_close, files_close = source_fingerprint(inputs["src_close"])
        check(set(files_batch) == set(files_r0), "11-30 的快照与 R0 快照的文件集合不同")
        check([k for k in files_batch if files_batch[k] != files_r0.get(k)] == ["internal/domain/jsonx_kind_test.go"],
              "11-30 的快照与 R0 快照应只差 R0-1 的夹具文件")
        check(fp_r0 == fp_resume, "R0 隔离实测的快照与续跑快照应相同")
        check(set(files_close) == set(files_resume), "补丁后的快照与续跑快照的文件集合不同")
        differing = sorted(k for k in files_close if files_close[k] != files_resume[k])
        check(differing == sorted(PATCHED_TESTS), f"补丁后的快照应只差三个测试文件：{differing}")
        for rel_file in differing:
            check(only_added(inputs["src_resume"] / rel_file, inputs["src_close"] / rel_file), f"{rel_file}: 补丁应只增不删")

        # 十项的逐项回执：基线全绿，九项由断言杀死且没有 panic，O20 仍存活。
        checkpoint = inputs["close"].with_name(inputs["close"].name + ".checkpoint")
        receipts = load_receipts(checkpoint)
        check(set(receipts) == set(RERUN) | {"baseline"}, f"回执的编号应为十项加基线：{sorted(receipts)}")
        check(all(len(v) == 1 for v in receipts.values()), "有编号留下不止一次尝试")
        base = receipts["baseline"][0]
        check(base["status"] == "survived", f"未变异基线没有全绿：{base['status']}")
        base_bad = [mark for mark in PANIC_MARKS if mark in base.get("raw", "")]
        check(not base_bad, f"未变异基线的输出里有 {base_bad}")
        for r in close:
            receipt = receipts[r["编号"]][0]
            check(r["状态"] == receipt["status"], f"{r['编号']}: TSV 与回执的状态不同")
            check(r["杀死它的用例"] == "; ".join(receipt["killed_by"]), f"{r['编号']}: TSV 的归因与回执的 killed_by 不同")
            raw = receipt.get("raw", "")
            bad = [mark for mark in PANIC_MARKS if mark in raw]
            check(not bad, f"{r['编号']}: 原始输出里有 {bad}")
            if r["编号"] == "S4-O20":
                check(r["状态"] == "survived" and not r["杀死它的用例"], f"O20 应仍为等价存活：{r['状态']}")
                continue
            check(r["状态"] == "killed" and r["杀死它的用例"], f"{r['编号']}: 应被杀死且有归因：{r['状态']}")
            check(ASSERT_LINE in raw, f"{r['编号']}: 原始输出里没有 _test.go:行号 的断言消息")

        # 沿用的 115 项：表里的状态与归因都等于当时的回执（同一编号有多次尝试时取最后一次）。
        resume_receipts = load_receipts(inputs["results"].with_name(inputs["results"].name + ".checkpoint"))
        for r in results:
            check(r["编号"] in resume_receipts, f"{r['编号']}: 续跑的回执缺失")
            last = resume_receipts[r["编号"]][-1]
            check(r["状态"] == last["status"], f"{r['编号']}: 续跑表里的状态与回执里最后一次尝试的状态不同")
            if r["状态"] in ("killed", "survived"):
                check(r["杀死它的用例"] == "; ".join(last["killed_by"]),
                      f"{r['编号']}: 续跑表里的归因与回执的 killed_by 不同")

        # 启动器与执行身份。
        launcher = json.loads(inputs["launcher_close"].read_text(encoding="utf-8"))
        identity_resume = json.loads(inputs["identity_resume"].read_text(encoding="utf-8"))
        identity_close = json.loads(inputs["identity_close"].read_text(encoding="utf-8"))
        limits = {"memory.max": "2147483648", "memory.swap.max": "0", "pids.max": "128"}
        check(identity_close["limits"] == limits and identity_resume["limits"] == limits, f"限额应为 {limits}")
        check(sorted(identity_close["selected"]) == sorted(RERUN), "定点复跑的选择器应为那十个编号")
        check(identity_close["baseline"] and identity_resume["baseline"], "两次运行都应先验证未变异基线")
        check(launcher["exit_code"] == 0 and "oom_killed=false" in launcher["container_state"],
              f"容器没有正常结束：{launcher['exit_code']}、{launcher['container_state']}")
        check(identity_close["source"] == fp_close and identity_resume["source"] == fp_resume, "identity.json 的源码指纹与现算的不同")
        runner_digest = file_digest(inputs["runner"])
        check(identity_close["runner"] == launcher["runner_sha256"] == runner_digest,
              "定点复跑用的运行器与仓库里的 run_all.py 指纹不一致")
        runner_resume = inputs["runner_resume"]
        check(identity_resume["runner"] == file_digest(runner_resume), "续跑证据的运行器指纹与其目录里的文件不一致")
        check(code_digest(runner_resume) == code_digest(inputs["runner"]), "续跑用的运行器与现在的运行器不止文档字符串不同")
        check(identity_close["definitions"] == launcher["definitions_sha256"] == file_digest(inputs["mutations"]),
              "定义指纹与当前清单不一致")
        check(launcher["launcher"] == "run_docker.sh", "定点复跑不是用 run_docker.sh 启动的")
        check(inputs["launcher_close"].name == inputs["close"].name + ".launcher.json", "启动记录应与结果文件同名")
        siblings = sorted(q.name for q in inputs["launcher_close"].parent.glob(inputs["launcher_close"].name + ".*.json"))
        check(not siblings, f"结果文件旁还有别的启动记录（同一输出被再次运行过）: {siblings}")
        check("--check" not in launcher.get("arguments", "").split(), "启动记录对应的是一次校验，不是实际运行")
        launcher_script = HERE / "run_docker.sh"
        check(launcher_script.is_file(), "仓库的 tools/mutation/ 下没有 run_docker.sh，无法比对启动脚本的指纹")
        check(launcher["launcher_sha256"] == file_digest(launcher_script),
              "启动记录里的启动脚本指纹与仓库里的 run_docker.sh 不同")
        check(identity_close["go"] == identity_resume["go"], "两次运行的 Go 环境不同")
        check(all(receipt.get("scope_oom_kill") == 0 and receipt.get("scope_oom") == 0 for v in receipts.values() for receipt in v),
              "十项或基线期间 cgroup 有 OOM 事件")
        # 镜像内的工具链：启动脚本取的是 go、compile、link、gofmt 四个文件（run_docker.sh 的工具链探针），应与宿主上的
        # 同名文件逐个相同。取指纹的那一步若失败，这里会是空数组。宿主升级 Go 之后这条会失败，那正是要人看一眼的意思。
        tools = launcher.get("image_tools_sha256", [])
        check({t["path"] for t in tools} == set(IMAGE_TOOLS), "启动记录里的镜像内工具链指纹应恰为 go、compile、link、gofmt 四项")
        check(all(Path(t["path"]).is_file() and file_digest(Path(t["path"])) == t["sha256"] for t in tools),
              "镜像内工具链的指纹与宿主上的同名文件不一致")

        # 合并：十项换成新结果。
        final = {i: dict(r) for i, r in by_id.items()}
        for r in close:
            final[r["编号"]] = {c: r[c] for c in COLS}
        check(len(final) == 351, f"合并后应恰 351 项：{len(final)}")
        tally: dict[str, int] = {}
        for r in final.values():
            tally[r["状态"]] = tally.get(r["状态"], 0) + 1
        check(tally == {"killed": 348, "survived": 3}, f"状态计数应为 killed 348、survived 3：{tally}")
        check({i for i, r in final.items() if r["状态"] == "survived"} == set(EQUIVALENT), "存活的应恰为三个等价条目")
        check(all(r["杀死它的用例"] for r in final.values() if r["状态"] == "killed"), "有 killed 的行没有归因")
        rerun_ids = set(RERUN)
        batch_ids = {r["编号"] for r in accepted}

        lines = ["\t".join(OUT_COLS)]
        for mid, m in current.items():
            r = final[mid]
            if mid in rerun_ids:
                origin, group, evidence = "close（S4-5 定点复跑 10 项）", "10", rel(checkpoint)
            elif mid in batch_ids:
                old = next(a for a in accepted if a["编号"] == mid)
                if old["原证据"].startswith("out/r0-isolation"):
                    origin, group = "accepted（R0-2 隔离实测 2 项）", "236-r0"
                else:
                    origin, group = "accepted（11-30 批跑 234 项）", "236"
                evidence = old["原证据"]
            else:
                origin, group = "results（12-01 受限续跑 115 项）", "115"
                evidence = rel(inputs["results"].with_name(inputs["results"].name + ".checkpoint"))
            # 证据路径一律是仓库下 out/ 里的相对路径；批跑项是照抄旧表的，这里替它把关。
            check(evidence.startswith("out/"), f"{mid}: 证据路径应是 out/ 下相对仓库根的路径：{evidence}")
            cells = [r[c] for c in COLS] + [origin, old_status[mid] if mid in rerun_ids else r["状态"],
                                              edits_digest(m["edits"]), group, EQUIVALENT.get(mid, ""), evidence]
            lines.append("\t".join(c.replace("\t", " ").replace("\n", " ") for c in cells))
        table = ("\n".join(lines) + "\n").encode("utf-8")

        summary = {
            "schema": 1, "generated_by": "merge_results.py",
            "table_sha256": hashlib.sha256(table).hexdigest(),
            "counts": tally, "total": len(final),
            "equivalent": EQUIVALENT,
            "rerun": RERUN, "edited_vs_frozen": EDITED, "reused": len(final) - len(RERUN),
            # 输入的文件记 sha256；源码快照是目录，指纹记在 source_groups 里。
            "inputs": {name: {"path": rel(path), "sha256": file_digest(path) if path.is_file() else None}
                       for name, path in inputs.items()},
            "definitions_sha256": file_digest(inputs["mutations"]),
            "frozen_definitions_sha256": file_digest(inputs["frozen_mutations"]),
            "batch_definitions_sha256": file_digest(inputs["batch_mutations"]),
            "runner_sha256": runner_digest,
            "runner_sha256_resume": file_digest(runner_resume),
            "runner_note": "续跑用的运行器与现在的只差模块文档字符串（语法树指纹相同）",
            "launcher_sha256": launcher["launcher_sha256"],
            "source_groups": {
                "236": {"items": 234, "source": rel(inputs["src_batch"]), "fingerprint": fp_batch},
                "236-r0": {"items": 2, "source": rel(inputs["src_r0"]), "fingerprint": fp_r0,
                           "ids": sorted(r["编号"] for r in accepted if r["原证据"].startswith("out/r0-isolation")),
                           "note": "R0-1 之后的夹具；与 236 组的快照只差 internal/domain/jsonx_kind_test.go"},
                "115": {"items": 115, "source": rel(inputs["src_resume"]), "fingerprint": fp_resume, "identity": identity_resume,
                        "note": "systemd scope 里跑的（R0-2 的 run_limited.sh）"},
                "10": {"items": 10, "source": rel(inputs["src_close"]), "fingerprint": fp_close, "identity": identity_close,
                       "launcher": launcher,
                       "note_receipts": "回执只保留每个子命令输出的头 24 KiB 与尾 8 KiB，panic 的筛查只覆盖这部分；"
                                        "T36 的失败用例很多，输出被截断过",
                       "patched_tests": PATCHED_TESTS,
                       "note": "续跑快照加测试补丁，三个测试文件只增不删；硬限额容器里跑的（run_docker.sh）"},
            },
            "limits": identity_close["limits"],
        }
        identity = (json.dumps(summary, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
        print(f"[合并] 恰 {len(final)} 个唯一编号：" + "、".join(f"{k} {v}" for k, v in sorted(tally.items())))
        print(f"[合并] 表 sha256 {summary['table_sha256']}")
        print(f"[合并] 三组源码指纹 236 {fp_batch[:16]}、115 {fp_resume[:16]}、10 {fp_close[:16]}")
        out.write_bytes(table)
        identity_out.write_bytes(identity)
        print(f"[合并] 已写入 {out} 与 {identity_out}")
        return 0
    except Fail as exc:
        sys.exit(f"[合并] 断言不满足，未写入任何文件：{exc}")


if __name__ == "__main__":
    sys.exit(main())
