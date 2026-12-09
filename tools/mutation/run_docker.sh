#!/bin/sh
# 在硬限额的容器里运行变异运行器。用途与 run_limited.sh 相同，是 R0-2「独立 cgroup v2 或有硬限制的容器」
# 的容器分支，用在用户管理器的 inotify 监视配额被别的进程占满的机器上：那种情况下 systemd-run --scope
# 建出的组没有 memory.* 文件，run_limited.sh 会被运行器自己的限额校验拒绝。
#
#   - 容器不联网、不拉取镜像；cgroup 命名空间用宿主的（--cgroupns=host），运行器才能从 /proc/self/cgroup
#     找到 docker-<id>.scope，读到生效的 memory.max、memory.swap.max、pids.max 与 memory.events；
#   - 限额与 run_limited.sh 相同：内存 2 GiB、swap 0、最多 128 个任务。运行器进程也在限额之内（见下）；
#   - 以当前用户运行；运行器目录、源码目录（只读）、输出目录、Go 缓存按宿主上的原路径挂载，证据都落在宿主上。
#     运行器的单实例锁是 /run/user/<uid>/quay-mutation.lock，只把这一个文件挂进容器
#     （整个 /run/user/<uid> 里有用户总线和别的套接字，不挂）；
#   - 宿主的 Go 模块缓存以 GOMODCACHE 给定，只读挂到容器的 /gomod 并设 GOMODCACHE=/gomod（S7 起源码依赖
#     coder/websocket，容器不联网，没有缓存就构建不了）。只读挂载就够：缓存目录对宿主的 uid 可写，容器正是
#     以这个 uid 运行，go 命令在 -mod=readonly 下不往缓存里写；构建缓存（GOCACHE）仍由宿主的 uid 写；
#   - 镜像固定为 golang:1.25.14-bookworm（与宿主的 Go 同版本，自带 python3），本地没有就退出。
#
# 与 run_limited.sh 的两点差别（R0-2 要求写明）：
#   1. 调度进程（运行器本身）也在 2 GiB 之内，不在限额之外；
#   2. 运行器进程被杀或 dockerd 重启时整容器退出（137 或 143），在跑的那一项没有逐项回执，其余已落盘；
#      用相同参数加 --resume 会重跑它。常规的超限（某条子命令超限）与 scope 相同：子进程被杀，运行器活着，
#      把这一项记为 resource 并停止调度。
# 每次运行在结果文件旁留下 <结果文件>.launcher.json：启动脚本、运行器与清单的指纹，镜像 ID 与镜像内工具链的
# 指纹，容器 ID、起止时刻、boot ID、退出码与容器的最终状态。其中 oom_killed 只说明容器里发生过 OOM：只有某条
# 子命令被杀、容器照常退出时它也为真。整容器是否被杀看退出码（137 或 143）与回执里那一项有没有留下。
#
# 用法与 run_limited.sh 相同，路径参数都必须是宿主上的绝对路径（不含空白）：
#   GOCACHE=<宿主上的 Go 缓存目录> GOMODCACHE=<宿主上的 Go 模块缓存目录> sh run_docker.sh \
#       --src <源码快照目录> --out <结果.tsv> [--only 编号,…] [--resume] [--check]
# 运行器会把工作目录、日志和默认的结果文件写在脚本所在的目录下，而 tools/ 属于冻结范围：正式运行前先把
# tools/mutation/ 整个复制到证据目录，从副本运行，收尾时再把结果表拷回（见 README「启动器」）。
set -u

runner_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
image=golang:1.25.14-bookworm
uid=$(id -u)
lock=/run/user/$uid/quay-mutation.lock

die() { echo "run_docker.sh: $*" >&2; exit 2; }

# 取某个选项的值（--opt 值 与 --opt=值 两种写法都认）。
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
out=$(opt_value --out "$@")
work=$(opt_value --work "$@")
logs=$(opt_value --logs "$@")
test -n "$src" || die "找不到 --src，无法挂载源码目录"
for pair in "src=$src" "out=$out" "work=$work" "logs=$logs"; do
    name=${pair%%=*}
    value=${pair#*=}
    test -n "$value" || continue
    case $value in /*) ;; *) die "--$name 必须是宿主上的绝对路径（容器内的工作目录与宿主不同）: $value" ;; esac
done
test -f "$src/go.mod" || die "--src 不是源码目录（找不到 go.mod）: $src"
test -n "${GOCACHE:-}" || die "请先设置 GOCACHE 指向宿主上的一个目录（容器内的默认缓存不落地）"
case ${GOCACHE:-} in /*) ;; *) die "GOCACHE 必须是绝对路径: ${GOCACHE:-}" ;; esac
test -d "$GOCACHE" || die "GOCACHE 不是目录: $GOCACHE"
# 模块缓存同样由调用者给定（go env GOMODCACHE 的值）：容器不联网，源码的依赖只能从宿主的缓存里读。
test -n "${GOMODCACHE:-}" || die "请先设置 GOMODCACHE 指向宿主上的 Go 模块缓存目录（go env GOMODCACHE；容器不联网，没有它构建不了）"
case ${GOMODCACHE:-} in /*) ;; *) die "GOMODCACHE 必须是绝对路径: ${GOMODCACHE:-}" ;; esac
test -d "$GOMODCACHE" || die "GOMODCACHE 不是目录: $GOMODCACHE"
modcache_in_container=/gomod
if test -n "$out"; then
    test -d "$(dirname -- "$out")" || die "--out 的目录不存在: $(dirname -- "$out")"
    launcher_record=$out.launcher.json
else
    launcher_record=$runner_dir/all-results-s4.tsv.launcher.json
fi
# 校验与列举不产生证据，不写记录；否则先校验再正式运行时，正式的那一份反而会被另存。
case " $* " in *" --check "*|*" --check-edits "*|*" --list "*) launcher_record="" ;; esac
# 不覆盖已有的记录：它记的是那一次正式运行的容器与起止时刻，合并时要引用。
if test -n "$launcher_record" && test -e "$launcher_record"; then
    launcher_record=$launcher_record.$(date -u +%Y%m%dT%H%M%SZ).json
    echo "run_docker.sh: 同名的启动记录已存在，本次的记录另存为 $launcher_record" >&2
fi
for extra in "$work" "$logs"; do
    test -n "$extra" || continue
    test -d "$(dirname -- "$extra")" || die "路径的上一级目录不存在: $extra"
done
test -d "/run/user/$uid" || die "运行器的单实例锁放在 /run/user/$uid，这个目录不存在"
touch "$lock" || die "无法创建锁文件 $lock"

docker image inspect "$image" --format '{{.Id}}' >/dev/null 2>&1 \
    || die "本地没有镜像 $image；本脚本不拉取镜像"

sha() { sha256sum -- "$1" | cut -c1-64; }
image_id=$(docker image inspect "$image" --format '{{.Id}}')
# 镜像里工具链的指纹：证明容器里编译用的 go、compile、link、gofmt 与宿主上是同一套。这个容器同样带限额。
tools=$(docker run --rm --init --pull=never --network none --security-opt no-new-privileges \
    --memory=64m --memory-swap=64m --pids-limit=16 --user "$uid:$(id -g)" --entrypoint sha256sum "$image" \
    /usr/local/go/bin/go /usr/local/go/pkg/tool/linux_amd64/compile /usr/local/go/pkg/tool/linux_amd64/link \
    /usr/local/go/bin/gofmt 2>/dev/null | awk '{print $1 "  " $2}')

# 挂载的目录都按原路径出现，结果与证据里写的是宿主路径。运行器目录可写（工作副本、日志、续跑证据都在它下面）。
# 输出写在运行器目录之外时，它的上一级要单独挂载：否则容器里那一层是 docker 为挂载点自建的 root 目录，写不进去。
mounts="-v $runner_dir:$runner_dir -v $src:$src:ro -v $GOCACHE:$GOCACHE -v $lock:$lock -v $GOMODCACHE:$modcache_in_container:ro"
if test -n "$out"; then
    out_parent=$(CDPATH= cd -- "$(dirname -- "$out")" && pwd)
    case $out_parent in
        "$runner_dir" | "$runner_dir"/*) ;;
        *) mounts="$mounts -v $out_parent:$out_parent" ;;
    esac
fi
# --cidfile 要求文件事先不存在，所以只取一个名字。
cidfile=$(mktemp -u /tmp/quay-run-docker-cid.XXXXXX)
start_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
start_s=$(date +%s)

# 被打断时也要走完下面的收尾：记下信号，等 docker run 返回后再处理（sh 会在前台命令结束后才执行 trap）。
interrupted=""
trap 'interrupted=129' HUP
trap 'interrupted=130' INT
trap 'interrupted=143' TERM

# 不用 --rm：读完容器的最终状态（是否被 OOM 杀、退出码、结束时刻）再删。docker events 在这台机器上
# 会被别的容器的健康检查事件冲掉，查不回几分钟前的终止事件，不能当死因证据。
docker run --pull=never --init --network none --cgroupns=host \
    --security-opt no-new-privileges \
    --memory=2g --memory-swap=2g --pids-limit=128 \
    --user "$uid:$(id -g)" --cidfile "$cidfile" --workdir /tmp \
    $mounts \
    -e HOME=/tmp -e GOPATH=/tmp/gopath -e GOCACHE="$GOCACHE" -e GOMODCACHE="$modcache_in_container" \
    -e HTTP_PROXY=http://127.0.0.1:1 -e HTTPS_PROXY=http://127.0.0.1:1 -e ALL_PROXY=http://127.0.0.1:1 -e NO_PROXY= \
    -e http_proxy=http://127.0.0.1:1 -e https_proxy=http://127.0.0.1:1 -e all_proxy=http://127.0.0.1:1 -e no_proxy= \
    "$image" python3 -B "$runner_dir/run_all.py" "$@"
code=$?
if test -n "$interrupted" && test "$code" = 0; then code=$interrupted; fi
trap - HUP INT TERM

end_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
end_s=$(date +%s)
container=$(cat "$cidfile" 2>/dev/null)
rm -f "$cidfile"
state="（没有拿到容器 ID）"
if test -n "$container"; then
    state=""
    # 启动器被打断而容器还在跑时先停掉它：已经落盘的回执不受影响。
    if test "$(docker inspect "$container" --format '{{.State.Running}}' 2>/dev/null)" = "true"; then
        docker stop -t 10 "$container" >/dev/null 2>&1
        state="stopped_by_launcher=true "
    fi
    state=$state$(docker inspect "$container" \
        --format 'oom_killed={{.State.OOMKilled}} exit_code={{.State.ExitCode}} error={{.State.Error}} finished_at={{.State.FinishedAt}}' 2>&1)
    if docker rm -f "$container" >/dev/null 2>&1; then
        state="$state removed=true"
    else
        state="$state removed=false（容器 $container 未能删除，现场保留）"
    fi
fi

# 记录用 json 模块写：容器状态或参数里出现引号、反斜杠时也是合法的 JSON。
if test -n "$launcher_record"; then
    LR_PATH=$launcher_record LR_LAUNCHER=$(sha "$0") LR_RUNNER=$(sha "$runner_dir/run_all.py") \
    LR_DEFS=$(sha "$runner_dir/mutations.py") LR_IMAGE=$image LR_IMAGE_ID=$image_id LR_TOOLS=$tools \
    LR_CONTAINER=$container LR_BOOT=$(cat /proc/sys/kernel/random/boot_id) LR_START=$start_at LR_END=$end_at \
    LR_SECONDS=$((end_s - start_s)) LR_CODE=$code LR_STATE=$state LR_ARGS=$(printf '%s ' "$@") \
    LR_MODCACHE_HOST=$GOMODCACHE LR_MODCACHE_IN=$modcache_in_container \
    python3 -I - <<'PY'
import json
import os

env = os.environ
tools = [{"sha256": line.split()[0], "path": line.split()[1]} for line in env["LR_TOOLS"].splitlines() if line.strip()]
record = {
    "launcher": "run_docker.sh",
    "launcher_sha256": env["LR_LAUNCHER"],
    "runner_sha256": env["LR_RUNNER"],
    "definitions_sha256": env["LR_DEFS"],
    "image": env["LR_IMAGE"],
    "image_id": env["LR_IMAGE_ID"],
    "image_tools_sha256": tools,
    "modcache": {"host": env["LR_MODCACHE_HOST"], "in_container": env["LR_MODCACHE_IN"], "readonly": True},
    "container_id": env["LR_CONTAINER"],
    "boot_id": env["LR_BOOT"],
    "started_at": env["LR_START"],
    "ended_at": env["LR_END"],
    "seconds": int(env["LR_SECONDS"]),
    "exit_code": int(env["LR_CODE"]),
    "container_state": env["LR_STATE"],
    "arguments": env["LR_ARGS"],
}
with open(env["LR_PATH"] + ".tmp", "w", encoding="utf-8") as f:
    json.dump(record, f, ensure_ascii=False, indent=2)
    f.write("\n")
PY
    if test $? -eq 0; then
        mv "$launcher_record.tmp" "$launcher_record"
    else
        echo "run_docker.sh: 启动记录写不出: $launcher_record" >&2
        rm -f "$launcher_record.tmp"
    fi
fi

case $code in
    129|130|137|143)
        echo "run_docker.sh: 容器整体结束（退出 $code），运行器可能没能留下当前编号的逐项证据，其余已落盘；用相同参数加 --resume 续跑。容器状态见 ${launcher_record:-（本次未写启动记录）}。" >&2 ;;
esac
exit "$code"
