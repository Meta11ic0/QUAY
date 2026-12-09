#!/bin/sh
# 对一份源码快照施加一个变异，在硬限额容器里跑完整的 go test，输出不截断地存到文件。
# 用途：运行器的回执只保留每个子命令输出的头 24 KiB 与尾 8 KiB，失败用例很多的变异（如 S4-T36）
# 的 panic 筛查因此不完整；正式复跑之后用它核对完整输出。限额与安全选项和 run_docker.sh 相同。
#
# 用法（路径都是宿主上的绝对路径）：
#   GOCACHE=<宿主上的 Go 缓存目录> GOMODCACHE=<宿主上的 Go 模块缓存目录> sh t36_full_output.sh \
#       --src <源码快照目录> --mutations <mutations.py 所在目录> --id S4-T36 --out <完整输出.log>
# 退出码是 go test 的退出码（变异被杀死时非 0）；参数或环境不对时退出 2。stdout 打印一行统计。
# 容器里的脚本经 stdin 传入：把源码快照复制到容器内的临时目录，施加变异，跑 go test，完整输出原样写出。
# 模块缓存与 run_docker.sh 相同：只读挂到 /gomod 并设 GOMODCACHE=/gomod（容器不联网，源码依赖 coder/websocket）。
set -u

image=golang:1.25.14-bookworm
uid=$(id -u)

die() { echo "t36_full_output.sh: $*" >&2; exit 2; }

opt_value() {
    opt=$1
    shift
    prev=""
    found=""
    for arg in "$@"; do
        if test "$prev" = "$opt"; then found=$arg; fi
        case $arg in "$opt="*) found=${arg#"$opt="} ;; esac
        prev=$arg
    done
    printf '%s\n' "$found"
}

src=$(opt_value --src "$@")
defs=$(opt_value --mutations "$@")
mid=$(opt_value --id "$@")
out=$(opt_value --out "$@")
for pair in "src=$src" "mutations=$defs" "out=$out"; do
    name=${pair%%=*}
    value=${pair#*=}
    case $value in /*) ;; *) die "--$name 必须是宿主上的绝对路径: ${value:-（缺）}" ;; esac
done
test -n "$mid" || die "缺少 --id"
test -f "$src/go.mod" || die "--src 不是源码目录（找不到 go.mod）: $src"
test -f "$defs/mutations.py" || die "--mutations 目录里没有 mutations.py: $defs"
test -e "$out" && die "--out 已存在，不覆盖: $out"
test -d "$(dirname -- "$out")" || die "--out 的目录不存在"
test -n "${GOCACHE:-}" || die "请先设置 GOCACHE 指向宿主上的一个目录"
case ${GOCACHE:-} in /*) ;; *) die "GOCACHE 必须是绝对路径: ${GOCACHE:-}" ;; esac
test -d "$GOCACHE" || die "GOCACHE 不是目录: $GOCACHE"
test -n "${GOMODCACHE:-}" || die "请先设置 GOMODCACHE 指向宿主上的 Go 模块缓存目录（go env GOMODCACHE）"
case ${GOMODCACHE:-} in /*) ;; *) die "GOMODCACHE 必须是绝对路径: ${GOMODCACHE:-}" ;; esac
test -d "$GOMODCACHE" || die "GOMODCACHE 不是目录: $GOMODCACHE"
docker image inspect "$image" --format '{{.Id}}' >/dev/null 2>&1 \
    || die "本地没有镜像 $image；本脚本不拉取镜像"

cidfile=$(mktemp -u /tmp/quay-t36-full-cid.XXXXXX)
interrupted=""
trap 'interrupted=130' INT
trap 'interrupted=143' TERM

# 源码与清单只读；容器不往宿主上写任何东西，完整输出经 stdout 交回，由本脚本落盘。
docker run --pull=never --init -i --network none --cgroupns=host \
    --security-opt no-new-privileges \
    --memory=2g --memory-swap=2g --pids-limit=128 \
    --user "$uid:$(id -g)" --cidfile "$cidfile" --workdir /tmp \
    -v "$src:$src:ro" -v "$defs:$defs:ro" -v "$GOCACHE:$GOCACHE" -v "$GOMODCACHE:/gomod:ro" \
    -e HOME=/tmp -e GOPATH=/tmp/gopath -e GOCACHE="$GOCACHE" -e GOMODCACHE=/gomod \
    -e HTTP_PROXY=http://127.0.0.1:1 -e HTTPS_PROXY=http://127.0.0.1:1 -e ALL_PROXY=http://127.0.0.1:1 -e NO_PROXY= \
    -e http_proxy=http://127.0.0.1:1 -e https_proxy=http://127.0.0.1:1 -e all_proxy=http://127.0.0.1:1 -e no_proxy= \
    "$image" python3 -B - "$src" "$defs" "$mid" > "$out.part" 2> "$out.stderr" <<'PY'
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

src, defs, mid = sys.argv[1:4]
sys.path.insert(0, defs)
import mutations  # noqa: E402

mutation = {m["id"]: m for m in mutations.MUTATIONS}.get(mid)
if mutation is None:
    sys.exit(f"清单里没有 {mid}")
work = Path(tempfile.mkdtemp(prefix="full-output-", dir="/tmp"))
try:
    tree = work / "src"
    shutil.copytree(src, tree, dirs_exist_ok=True)
    for rel, old, new in mutation["edits"]:
        path = tree / rel
        text = path.read_text(encoding="utf-8")
        if text.count(old) != 1:
            sys.exit(f"{rel}: 原串出现 {text.count(old)} 次（应恰好 1 次）")
        path.write_text(text.replace(old, new, 1), encoding="utf-8")
    env = dict(os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off", GOWORK="off",
               GOFLAGS="-buildvcs=false -p=1 -mod=readonly", GOMAXPROCS="2")
    result = subprocess.run(["go", "test", "-count=1", "./..."], cwd=tree, env=env,
                            stdout=sys.stdout, stderr=subprocess.STDOUT)
    sys.stdout.flush()
    sys.exit(result.returncode)
finally:
    shutil.rmtree(work, ignore_errors=True)
PY
code=$?
trap - INT TERM
if test -n "$interrupted" && test "$code" = 0; then code=$interrupted; fi

container=$(cat "$cidfile" 2>/dev/null)
rm -f "$cidfile"
if test -n "$container"; then
    test "$(docker inspect "$container" --format '{{.State.Running}}' 2>/dev/null)" = "true" && docker stop -t 10 "$container" >/dev/null 2>&1
    docker rm -f "$container" >/dev/null 2>&1
fi
test -s "$out.stderr" || rm -f "$out.stderr"

# go test 被信号或超时终止时（退出码不是 0、1、2），或者输出是空的，都不算一次有效的核对。
if test "$code" -gt 2 || test ! -s "$out.part"; then
    echo "t36_full_output.sh: go test 没有正常结束（退出 $code），输出不算完整；stderr 见 $out.stderr" >&2
    exit "$code"
fi
mv "$out.part" "$out"
TFO_ID=$mid TFO_CODE=$code python3 -I -B - "$out" <<'PY'
import os
import sys
from pathlib import Path

data = Path(sys.argv[1]).read_bytes()
fail = sum(1 for line in data.splitlines() if line.lstrip().startswith(b"--- FAIL:"))
print("id=%s go_test_exit=%s fail_lines=%d panic=%d sigsegv=%d fatal_error=%d bytes=%d" % (
    os.environ["TFO_ID"], os.environ["TFO_CODE"], fail,
    data.count(b"panic:"), data.count(b"SIGSEGV"), data.count(b"fatal error:"), len(data)))
PY
exit "$code"
