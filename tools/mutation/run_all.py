#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""quay 变异运行器。

每个变异在一份独立的源码副本上施加，依次执行：
  1. 校验原串在该文件里恰好出现一次（同一变异的多处编辑按顺序逐个校验并替换）；
  2. 对改动的 .go 文件先 gofmt -l 检查、再 gofmt -w 规整（模板等非 Go 文件不处理）；
  3. GOTOOLCHAIN=local go build ./... 与 go vet ./...，任一失败记为 invalid；
  4. GOTOOLCHAIN=local go test -count=1 ./...，能定位到失败用例时记为 killed，并从输出里取出
     ``--- FAIL: TestXxx`` 与 ``FAIL\\texample.com/quay/...`` 记下杀死了它的包与用例；
     全部通过记为 survived。
副本用完即删。GOPROXY=off，单路在隔离 scope 内执行。

用法：
  sh run_limited.sh --src <源码快照目录> --out <结果.tsv>
  sh run_limited.sh --src <源码快照目录> --out <结果.tsv> --resume
  sh run_limited.sh --src <源码快照目录> --only C1,TS-T2
  sh run_limited.sh --src <源码快照目录> --check
  python3 -B run_all.py --src <源码快照目录> --check-edits
  python3 -B run_all.py --list

killed 和 survived 是可续跑的终态。invalid 表示构建或 vet 失败，
error 表示定义错误或测试失败无用例归因，timeout 与 resource 停止调度。
默认先在未变异副本验证 build、vet、test。
"""
from __future__ import annotations

import argparse
import fcntl
import hashlib
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

MAX_JOBS = 1
MEMORY_MAX = 2 << 30
TASKS_MAX = 128
CGROUP = None
TEST_TIMEOUT = 180  # 单个变异测试的墙钟上限
BUILD_TIMEOUT = 180
LOG_HEAD, LOG_TAIL = 24 << 10, 8 << 10  # 每个子命令的输出只留头尾各一段（有的变异会让用例打出几百 MB）

FAIL_TEST = re.compile(r"^\s*--- FAIL: (\S+)")
PKG_LINE = re.compile(r"^(ok|FAIL|\?)\s+(\S+)(.*)$")
FAIL_TEST_B = re.compile(rb"^\s*--- FAIL: (\S+)")
PKG_LINE_B = re.compile(rb"^(ok|FAIL|\?)\s+(\S+)(.*)$")
LINE_PREFIX = 200  # 判断一行是不是上面两种行，只看行首这么多字节


class DefError(Exception):
    """定义有误：原串找不到或不唯一。"""


def go_env() -> dict:
    env = os.environ.copy()
    env["GOTOOLCHAIN"] = "local"
    env["GOPROXY"] = "off"
    env["GOSUMDB"] = "off"
    env["GOWORK"] = "off"
    # 快照不含 Git 元数据，即使暂存目录的上层碰巧存在 .git。-mod=readonly：模块缓存是只读挂进容器的，
    # 也不许 go 命令改快照里的 go.mod 与 go.sum。
    env["GOFLAGS"] = "-buildvcs=false -p=1 -mod=readonly"
    env["GOMAXPROCS"] = "2"
    return env


def require_limits() -> Path:
    try:
        entry = next(line for line in Path("/proc/self/cgroup").read_text().splitlines()
                     if line.startswith("0::/"))
        group = Path("/sys/fs/cgroup") / entry[4:]
        if not group.name.endswith(".scope") or group.name == "init.scope":
            raise ValueError("须在独立的临时 scope 中运行")
        for name, ceiling in (("memory.max", MEMORY_MAX), ("memory.swap.max", 0),
                              ("pids.max", TASKS_MAX)):
            actual = int((group / name).read_text().strip())
            if not 0 <= actual <= ceiling:
                raise ValueError(f"{name}={actual} 超过允许值 {ceiling}")
        memory_hits(group)
    except (OSError, ValueError, StopIteration, KeyError) as exc:
        sys.exit(f"未验证硬资源限额，已拒绝启动：{exc}。请使用 run_limited.sh。")
    return group


def memory_hits(group: Path) -> tuple[int, int]:
    stats = dict(line.split() for line in (group / "memory.events").read_text().splitlines())
    return int(stats["oom"]), int(stats["oom_kill"])


class ResourceError(Exception):
    pass


class CommandTimeout(Exception):
    pass


def run_cmd(argv, cwd, timeout: int) -> dict:
    """运行子命令，返回 {code, out, fail_lines}。

    out 只留输出的头 LOG_HEAD 与尾 LOG_TAIL 个字节；go test 的 ``--- FAIL:`` 与
    ``FAIL\\t包名`` 行在读的时候逐行挑出来，全量放进 fail_lines。
    超时按进程组整组终止（go test 与它起的测试进程一起），code 记 124。
    """
    memory = dict(line.split(":", 1) for line in Path("/proc/meminfo").read_text().splitlines())
    if int(memory["MemAvailable"].split()[0]) < (MEMORY_MAX >> 10) + (1 << 20):
        raise ResourceError("WSL 可用内存低于 3 GiB，已停止启动子命令")
    before = memory_hits(CGROUP)
    proc = subprocess.Popen(
        argv, cwd=cwd, env=go_env(), stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        start_new_session=True,
    )
    head = bytearray()
    tail = bytearray()
    fail_lines: list[str] = []
    line_head = bytearray()  # 当前这一行的行首，最多 LINE_PREFIX 个字节

    def feed(chunk: bytes) -> None:
        pos = 0
        while True:
            nl = chunk.find(b"\n", pos)
            stop = len(chunk) if nl < 0 else nl
            if len(line_head) < LINE_PREFIX:
                line_head.extend(chunk[pos:min(stop, pos + LINE_PREFIX - len(line_head))])
            if nl < 0:
                return
            if len(fail_lines) < 4096 and (FAIL_TEST_B.match(line_head) or PKG_LINE_B.match(line_head)):
                fail_lines.append(bytes(line_head).decode("utf-8", "replace").rstrip())
            line_head.clear()
            pos = nl + 1

    def reader() -> None:
        assert proc.stdout is not None
        while True:
            chunk = proc.stdout.read1(1 << 16)
            if not chunk:
                return
            room = LOG_HEAD - len(head)
            if room > 0:
                head.extend(chunk[:room])
            tail.extend(chunk)
            if len(tail) > LOG_TAIL:
                del tail[:-LOG_TAIL]
            feed(chunk)

    th = threading.Thread(target=reader, daemon=True)
    th.start()
    try:
        code = proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except OSError:
            proc.kill()
        proc.wait()
        th.join(30)
        code = 124
        note = f"\n[运行器] 超过 {timeout} 秒仍未结束，已按进程组终止\n"
    else:
        th.join(3)
        note = ""
        if th.is_alive():
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            th.join(3)
            code = 124
            note = "\n[运行器] 子进程遗留输出管道，已停止作业\n"
    out = head.decode("utf-8", "replace")
    if len(tail) and tail != head[-len(tail):]:
        out += f"\n[运行器] 输出过长，中间已截去，只留末尾 {LOG_TAIL} 字节]\n" + tail.decode("utf-8", "replace")
    after = memory_hits(CGROUP)
    if after != before or code == -signal.SIGKILL:
        raise ResourceError(f"子命令资源终止：退出 {code}，OOM 计数 {before} → {after}\n{out}{note}")
    if code == 124:
        raise CommandTimeout(f"{out}{note}")
    return {"code": code, "out": out + note, "fail_lines": fail_lines}


def parse_failures(lines: list[str]) -> list[str]:
    """把 go test 的失败行整理成「包:用例」。

    go test 按包分块输出：块内是失败用例的 ``--- FAIL:`` 行，块尾是 ``FAIL\\t<包名>``。
    子用例的行有缩进，父用例的行顶格；两者都记，去重后保持出现顺序。
    """
    result: list[str] = []
    pending: list[str] = []
    for line in lines:
        m = FAIL_TEST.match(line)
        if m:
            pending.append(m.group(1))
            continue
        m = PKG_LINE.match(line)
        if m:
            status, pkg = m.group(1), m.group(2)
            if status == "FAIL":
                for t in pending:
                    key = f"{pkg}:{t}"
                    if key not in result:
                        result.append(key)
            pending = []
    return result


def edited_sources(src: Path, mut: dict) -> dict[str, str]:
    """按编辑顺序校验原串并得到各文件替换后的内容，不写入磁盘。"""
    edited: dict[str, str] = {}
    for rel, old, new in mut["edits"]:
        try:
            text = edited[rel] if rel in edited else (src / rel).read_text(encoding="utf-8")
        except (OSError, UnicodeError) as e:
            raise DefError(f"{rel}: 读不到文件（{e}）") from e
        n = text.count(old)
        if n != 1:
            raise DefError(f"{rel}: 原串出现 {n} 次（应恰好 1 次）: {old[:60]!r}")
        edited[rel] = text.replace(old, new, 1)
    return edited


def apply_mutation(src: Path, mut: dict) -> tuple[list[str], bool]:
    """把变异施加到副本上。返回 (改动的文件, gofmt 是否改动过内容)。"""
    edited = edited_sources(src, mut)
    for rel, content in edited.items():
        (src / rel).write_text(content, encoding="utf-8")
    gofmt_fixed = False
    # Go 文件以 gofmt 的结果为准：先看它会不会改动，再落盘。
    for rel in edited:
        if not rel.endswith(".go"):
            continue
        r = run_cmd(["gofmt", "-l", rel], str(src), 60)
        if r["code"] != 0:
            raise DefError(f"{rel}: gofmt 报错: {r['out'].strip()[:200]}")
        if r["out"].strip():
            gofmt_fixed = True
            r = run_cmd(["gofmt", "-w", rel], str(src), 60)
            if r["code"] != 0:
                raise DefError(f"{rel}: gofmt -w 报错: {r['out'].strip()[:200]}")
    return list(edited), gofmt_fixed


def check_edits(src: Path, mutations: list[dict]) -> int:
    failures = 0
    for mutation in mutations:
        try:
            edited_sources(src, mutation)
        except DefError as e:
            failures += 1
            print(f"{mutation['id']}: {e}", file=sys.stderr)
    print(f"[原串校验] 共 {len(mutations)} 个，失败 {failures} 个")
    return int(failures != 0)


class Runner:
    def __init__(self, src: Path, work: Path, logs: Path | None):
        self.src = src
        self.work = work
        self.logs = logs
        self.lock = threading.Lock()

    def make_copy(self, tag: str) -> Path:
        """为一次任务建一份独立的源码副本。目录名带随机后缀，任务之间绝不共用。"""
        with self.lock:
            self.work.mkdir(parents=True, exist_ok=True)
            dst = Path(tempfile.mkdtemp(prefix=tag + "-", dir=str(self.work)))
        shutil.copytree(self.src, dst, dirs_exist_ok=True)
        return dst

    def drop_copy(self, d: Path) -> None:
        """只删自己建的那一份；路径必须落在工作目录之内。"""
        d = d.resolve()
        root = self.work.resolve()
        if root != d and root in d.parents:
            shutil.rmtree(d, ignore_errors=True)

    def build_and_vet(self, d: Path) -> tuple[str, str]:
        r = run_cmd(["go", "build", "./..."], str(d), BUILD_TIMEOUT)
        if r["code"] != 0:
            return "invalid", f"[go build 退出 {r['code']}]\n{r['out']}"
        r = run_cmd(["go", "vet", "./..."], str(d), BUILD_TIMEOUT)
        if r["code"] != 0:
            return "invalid", f"[go vet 退出 {r['code']}]\n{r['out']}"
        return "", ""

    def one(self, mut: dict | None, do_test: bool) -> dict:
        """跑一个变异（mut 为 None 时是未变异的基线）。"""
        tag = "baseline" if mut is None else mut["id"]
        t0 = time.monotonic()
        res = {"id": tag, "status": "", "killed_by": [], "gofmt_fixed": False, "detail": "", "raw": "", "files": []}
        d = self.make_copy(re.sub(r"[^A-Za-z0-9._-]", "_", tag))
        try:
            if mut is not None:
                try:
                    res["files"], res["gofmt_fixed"] = apply_mutation(d, mut)
                except DefError as e:
                    res["status"], res["detail"] = "error", str(e)
                    return res
            status, detail = self.build_and_vet(d)
            if status:
                res["status"], res["detail"] = status, detail
                return res
            if do_test:
                r = run_cmd(["go", "test", "-count=1", "./..."], str(d), TEST_TIMEOUT)
                res["raw"] = r["out"]
                if r["code"] == 124 or (r["code"] != 0 and "panic: test timed out after " in r["out"]):
                    res["status"] = "timeout"
                elif r["code"] != 0:
                    res["killed_by"] = parse_failures(r["fail_lines"])
                    if res["killed_by"]:
                        res["status"] = "killed"
                    else:
                        res["status"] = "error"
                        res["detail"] = f"go test 退出 {r['code']}，未定位到失败用例"
                else:
                    res["status"] = "survived"
            else:
                res["status"] = "ok"
        except CommandTimeout as exc:
            res["status"], res["detail"] = "timeout", str(exc)
        except ResourceError as exc:
            res["status"], res["detail"] = "resource", str(exc)
        finally:
            self.drop_copy(d)
            res["seconds"] = round(time.monotonic() - t0, 2)
            res["scope_oom"], res["scope_oom_kill"] = memory_hits(CGROUP)
            peak = CGROUP / "memory.peak"
            if peak.is_file():
                res["scope_memory_peak_bytes"] = int(peak.read_text().strip())
        return res


def tsv_row(cols) -> str:
    return "\t".join(str(c).replace("\t", " ").replace("\r", " ").replace("\n", " ") for c in cols) + "\n"


def select(muts, args):
    if args.only:
        want = [x.strip() for x in args.only.split(",") if x.strip()]
        known = {m["id"] for m in muts}
        missing = [w for w in want if w not in known]
        if missing:
            sys.exit(f"未知的变异编号: {', '.join(missing)}")
        muts = [m for m in muts if m["id"] in want]
    if args.group:
        muts = [m for m in muts if m["group"] == args.group]
    return muts


def check_unique_ids(muts) -> None:
    seen: dict[str, int] = {}
    for m in muts:
        seen[m["id"]] = seen.get(m["id"], 0) + 1
    dup = sorted(k for k, v in seen.items() if v > 1)
    if dup:
        sys.exit(f"变异编号重复: {', '.join(dup)}")


def file_digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def checkpoint_identity(src, muts, no_baseline):
    paths = []
    for path in sorted(src.rglob("*")):
        if path.is_symlink():
            sys.exit(f"续跑快照不得包含符号链接：{path}")
        if path.is_file():
            paths.append((path.relative_to(src).as_posix(), path.stat().st_mode & 0o777, file_digest(path)))
    version = run_cmd(["go", "env", "-json", "GOVERSION", "GOOS", "GOARCH",
                       "CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS"], str(src), 30)
    if version["code"] != 0:
        sys.exit(f"无法读取 Go 执行环境：{version['out']}")
    return {
        "schema": 1, "source": hashlib.sha256(json.dumps(paths).encode()).hexdigest(),
        "runner": file_digest(Path(__file__)), "definitions": file_digest(HERE / "mutations.py"),
        "selected": [m["id"] for m in muts], "baseline": not no_baseline,
        "go": json.loads(version["out"]), "go_path": shutil.which("go"),
        "limits": {name: (CGROUP / name).read_text().strip()
                   for name in ("memory.max", "memory.swap.max", "pids.max")},
    }


def write_receipt(path, value):
    fd, name = tempfile.mkstemp(dir=path.parent, prefix=".receipt-")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(value, f, ensure_ascii=False)
            f.flush()
            os.fsync(f.fileno())
        os.replace(name, path)
        fd_dir = os.open(path.parent, os.O_DIRECTORY)
        try:
            os.fsync(fd_dir)
        finally:
            os.close(fd_dir)
    finally:
        Path(name).unlink(missing_ok=True)


class Checkpoint:
    def __init__(self, output, identity, resume):
        self.root = output.with_name(output.name + ".checkpoint")
        self.items = {}
        try:
            if not resume:
                if output.exists():
                    sys.exit(f"已有结果 {output}，请使用 --resume 或新路径")
                self.root.mkdir()
                write_receipt(self.root / "identity.json", identity)
                return
            if self.read(self.root / "identity.json") != identity:
                sys.exit(f"续跑身份不符：{self.root / 'identity.json'}。请换新输出路径。")
            allowed = set(identity["selected"])
            if identity["baseline"]:
                allowed.add("baseline")
            for path in sorted(self.root.glob("attempt-*.json")):
                result = self.read(path)
                tag = result["id"]
                if tag not in allowed or result["status"] not in {
                    "killed", "survived", "invalid", "error", "timeout", "resource"
                } or not isinstance(result["killed_by"], list) or not all(
                    isinstance(item, str) and item.strip() for item in result["killed_by"]
                ) or not isinstance(result["seconds"], (int, float)):
                    sys.exit(f"续跑证据无效：{path}")
                records = self.items.setdefault(tag, [])
                if path.name != self.name(tag, len(records) + 1):
                    sys.exit(f"续跑证据编号不符：{path}")
                records.append(result)
        except (OSError, ValueError, TypeError, KeyError) as exc:
            sys.exit(f"无法打开续跑证据 {self.root}：{exc}")

    @staticmethod
    def read(path):
        try:
            return json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError) as exc:
            sys.exit(f"无法读取续跑证据 {path}：{exc}")

    @staticmethod
    def name(tag, number):
        return f"attempt-{tag.encode().hex()}-{number:06d}.json"

    def reusable(self, tag):
        records = self.items.get(tag, [])
        if records:
            result = records[-1]
            if result["status"] == "survived" or (
                result["status"] == "killed" and result["killed_by"]
            ):
                return result
        return None

    def add(self, result):
        records = self.items.setdefault(result["id"], [])
        write_receipt(self.root / self.name(result["id"], len(records) + 1), result)
        records.append(result)


def output_path(args):
    partial = bool(args.only or args.group)
    return Path(args.out).resolve() if args.out else HERE / (
        "partial-results.tsv" if partial else "all-results-s4.tsv"
    )


def save_progress(args, muts, results, logs):
    if logs is not None:
        logs.mkdir(parents=True, exist_ok=True)
        by_id = {m["id"]: m for m in muts}
        stamp = time.strftime("%Y-%m-%d %H:%M:%S")
        for r in results[-1:]:
            # 首行带写入时间：局部重跑只会更新选中编号的日志，其余日志是更早一次运行留下的。
            body = [f"# {r['id']}  {r['status']}  {r['seconds']}s  写于 {stamp}",
                    "# " + by_id[r["id"]]["desc"], ""]
            if r.get("detail"):
                body.append(r["detail"])
            body.append(r.get("raw", ""))
            path = logs / (r["id"].replace("/", "_") + ".log")
            if not path.exists():
                path.write_text("\n".join(body), encoding="utf-8")

    partial = bool(args.only or args.group)
    out = output_path(args)
    tmp = out.with_name(out.name + ".tmp")
    with tmp.open("w", encoding="utf-8", newline="\n") as f:
        f.write(tsv_row(["编号", "提出方", "主题", "文件", "状态", "杀死它的用例", "耗时秒"]))
        by_id = {m["id"]: m for m in muts}
        for r in results:
            m = by_id[r["id"]]
            files = ";".join(sorted({e[0] for e in m["edits"]}))
            f.write(tsv_row([r["id"], m["proposer"], m["group"], files, r["status"],
                             "; ".join(r["killed_by"]), f"{r['seconds']:.2f}"]))
    tmp.replace(out)
    return out, partial


def main() -> int:
    global CGROUP
    ap = argparse.ArgumentParser(description="quay 变异运行器")
    ap.add_argument("--src", help="源码目录；默认取环境变量 QUAY_MUT_SRC")
    ap.add_argument("--work", help="存放源码副本的工作目录；默认 <脚本目录>/work")
    ap.add_argument("--out", help="结果 TSV；全量默认 <脚本目录>/all-results-s4.tsv，"
                                  "--only/--group 的局部重跑默认 <脚本目录>/partial-results.tsv")
    ap.add_argument("--logs", help="逐个变异的原始输出目录（只留头尾）；默认 <脚本目录>/logs，--check 时不写")
    ap.add_argument("--jobs", type=int, default=MAX_JOBS, help=f"并行度，默认与上限都是 {MAX_JOBS}")
    modes = ap.add_mutually_exclusive_group()
    modes.add_argument("--check", action="store_true", help="只校验定义：原串唯一、gofmt、go build、go vet，不跑测试")
    modes.add_argument("--check-edits", action="store_true", help="只校验原串，各文件的编辑依次校验，不写文件")
    modes.add_argument("--list", action="store_true", help="列出全部定义后退出（不需要源码）")
    ap.add_argument("--only", help="只处理这些编号（逗号分隔）")
    ap.add_argument("--group", help="只处理这个主题组")
    ap.add_argument("--no-baseline", action="store_true", help="跑测试前不做「未变异的副本全绿」检查")
    ap.add_argument("--resume", action="store_true", help="用同一输出路径和参数恢复逐项证据")
    args = ap.parse_args()
    if args.resume and (args.check or args.check_edits or args.list):
        ap.error("--resume 只用于实际变异测试")

    from mutations import MUTATIONS, GROUP_ORDER  # 延迟导入，--list 之外的错误信息更清楚

    check_unique_ids(MUTATIONS)
    if args.list:
        groups: dict[str, int] = {}
        for m in MUTATIONS:
            groups[m["group"]] = groups.get(m["group"], 0) + 1
        for m in MUTATIONS:
            files = ";".join(sorted({e[0] for e in m["edits"]}))
            print(f"{m['id']}\t{m['proposer']}\t{m['group']}\t{files}\t{m['desc']}")
        print(f"# 共 {len(MUTATIONS)} 个；分组: " + "、".join(f"{g} {groups.get(g, 0)}" for g in GROUP_ORDER),
              file=sys.stderr)
        return 0

    jobs = max(1, min(args.jobs, MAX_JOBS))
    src = Path(args.src or os.environ.get("QUAY_MUT_SRC", "")).resolve()
    if not args.src and not os.environ.get("QUAY_MUT_SRC"):
        sys.exit("缺少源码目录：请用 --src 或 QUAY_MUT_SRC 指定")
    if not (src / "go.mod").is_file():
        sys.exit(f"源码目录不对（找不到 go.mod）: {src}")
    muts = select(MUTATIONS, args)
    if not muts:
        sys.exit("没有选中任何变异")
    if args.check_edits:
        return check_edits(src, muts)

    CGROUP = require_limits()
    lock = (Path("/run/user") / str(os.getuid()) / "quay-mutation.lock").open("a")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        sys.exit("已有一个变异运行器在执行")

    # 源码目录不能包含运行器目录（否则副本会把 work/、logs/ 一起复制进去）；它是运行器目录的子目录没关系。
    if src == HERE or src in HERE.parents:
        sys.exit(f"源码目录不能包含运行器目录 {HERE}: {src}")

    work = Path(args.work).resolve() if args.work else HERE / "work"
    if HERE not in work.parents:
        sys.exit(f"工作目录必须位于 {HERE} 之下（删除副本时只对这个前缀动手）: {work}")
    if work == src or src in work.parents:
        sys.exit(f"工作目录不能位于源码目录内: {work}")
    logs = Path(args.logs).resolve() if args.logs else (None if args.check else HERE / "logs")
    if logs is not None and HERE not in logs.parents:
        sys.exit(f"日志目录必须位于 {HERE} 之下: {logs}")

    runner = Runner(src, work, logs)
    leftover = sorted(p.name for p in work.iterdir()) if work.is_dir() else []
    if leftover:
        # 上一次运行被强行中断时会留下副本。本次运行不碰它们（各用各的目录），只提醒。
        print(f"[提醒] 工作目录里有 {len(leftover)} 个上次运行留下的副本，确认没有别的运行在用后可删除: {work}",
              flush=True)

    checkpoint = None
    if not args.check:
        try:
            identity = checkpoint_identity(src, muts, args.no_baseline)
        except (CommandTimeout, ResourceError) as exc:
            sys.exit(f"无法建立执行身份：{exc}")
        checkpoint = Checkpoint(output_path(args), identity, args.resume)

    if not args.check and not args.no_baseline:
        print("[基线] 未变异的副本上跑 go build、go vet、go test …", flush=True)
        base = checkpoint.reusable("baseline")
        if base is None:
            base = runner.one(None, True)
            checkpoint.add(base)
        if base["status"] != "survived":
            sys.exit("[基线] 未变异的副本没有全绿，状态 %s：\n%s\n不往下跑。" % (
                base["status"], (base["raw"] or base["detail"])[-4000:]))
        print(f"[基线] 全绿，{base['seconds']} 秒", flush=True)

    t0 = time.monotonic()
    results: list[dict] = []
    for done, mutation in enumerate(muts, 1):
        r = checkpoint.reusable(mutation["id"]) if checkpoint else None
        if r is None:
            r = runner.one(mutation, not args.check)
            if checkpoint:
                checkpoint.add(r)
        else:
            print(f"复用 {mutation['id']} 的已提交结果", flush=True)
        results.append(r)
        if not args.check:
            out, partial = save_progress(args, muts, results, logs)
        killers = "; ".join(r["killed_by"]) or "-"
        fixed = "  [gofmt 规整过]" if r["gofmt_fixed"] else ""
        print(f"[{done}/{len(muts)}] {r['id']:<34} {r['status']:<8} {r['seconds']:>7.2f}s  {killers}{fixed}",
              flush=True)
        if r["status"] in ("resource", "timeout"):
            print("本次作业已停止调度，请先查看资源或超时证据。", flush=True)
            break
    order = {m["id"]: i for i, m in enumerate(muts)}
    results.sort(key=lambda r: order[r["id"]])

    tally: dict[str, int] = {}
    for r in results:
        tally[r["status"]] = tally.get(r["status"], 0) + 1
    total = time.monotonic() - t0
    print(f"[汇总] 共 {len(results)} 个，{jobs} 路并行，耗时 {total:.0f} 秒: " +
          "、".join(f"{k} {v}" for k, v in sorted(tally.items())), flush=True)
    for r in results:
        if r["status"] not in ("killed", "ok"):
            print(f"  {r['status']}: {r['id']}  {r.get('detail', '')[:300]}")
    fixed = [r["id"] for r in results if r["gofmt_fixed"]]
    print(f"[gofmt] 替换串本身不是 gofmt 结果、施加后由 gofmt 规整的: {len(fixed)} 个" +
          (": " + ", ".join(fixed) if fixed else ""), flush=True)

    if args.check:
        return 0 if all(r["status"] == "ok" for r in results) else 1

    print(f"[结果] 已写入 {out}" + ("（局部重跑：只含本次选中的变异）" if partial else ""))
    return 0 if all(r["status"] in ("killed", "survived") for r in results) else 1


if __name__ == "__main__":
    sys.exit(main())
