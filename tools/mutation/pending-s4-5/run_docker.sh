#!/bin/sh
# 在硬限额的容器里运行变异运行器。用途与 run_limited.sh 相同，是 R0-2「独立 cgroup v2 或有硬限制的容器」
# 的容器分支，用在用户管理器的 inotify 监视配额被别的进程占满的机器上：那种情况下 systemd-run --scope
# 建出的组没有 memory.* 文件，run_limited.sh 会被运行器自己的限额校验拒绝。
#
#   - 容器不联网、不拉取镜像；cgroup 命名空间用宿主的（--cgroupns=host），运行器才能从 /proc/self/cgroup
#     找到 docker-<id>.scope，读到生效的 memory.max、memory.swap.max、pids.max 与 memory.events；
#   - 限额与 run_limited.sh 相同：内存 2 GiB、swap 0、最多 128 个任务。运行器进程也在限额之内（见下）；
#   - 以当前用户运行；运行器的上一级目录、源码目录、输出目录与 Go 缓存按宿主上的原路径挂载，证据都落在宿主上；
#     源码目录只读。运行器的单实例锁是 /run/user/<uid>/quay-mutation.lock，只把这一个文件挂进容器
#     （整个 /run/user/<uid> 里有用户总线和别的套接字，不挂）；
#   - 镜像固定为 golang:1.25.14-bookworm（与宿主的 Go 同版本，自带 python3），本地没有就退出。
#
# 与 run_limited.sh 的两点差别（R0-2 要求写明）：
#   1. 调度进程（运行器本身）也在 2 GiB 之内，不在限额之外；
#   2. 运行器进程被杀或 dockerd 重启时整容器退出（137 或 143），在跑的那一项没有逐项回执，其余已落盘；
#      用相同参数加 --resume 会重跑它。常规的超限（某条子命令超限）与 scope 相同：子进程被杀，运行器活着，
#      把这一项记为 resource 并停止调度。
# 每次运行在结果文件旁留下 <结果文件>.launcher.json：启动脚本、运行器与镜像的指纹，容器 ID、起止时刻、
# boot ID、退出码，以及容器的最终状态。其中 oom_killed 只说明容器里发生过 OOM：只有某条子命令被杀、
# 容器照常退出时它也为真。整容器是否被杀看退出码（137 或 143）与回执里那一项有没有留下。
#
# 用法与 run_limited.sh 相同，路径参数都必须是宿主上的绝对路径：
#   GOCACHE=<宿主上的 Go 缓存目录> sh run_docker.sh --src <源码快照目录> --out <结果.tsv> [--only 编号,…] [--resume] [--check]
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
# 镜像里工具链的指纹：证明容器里编译用的 go、compile、link 与宿主上是同一套。
tools=$(docker run --rm --network none --pull=never --user "$uid:$(id -g)" --entrypoint sha256sum "$image" \
    /usr/local/go/bin/go /usr/local/go/pkg/tool/linux_amd64/compile /usr/local/go/pkg/tool/linux_amd64/link \
    /usr/local/go/bin/gofmt 2>/dev/null | awk '{print $1 "  " $2}')

# 挂载的目录都按原路径出现，结果与证据里写的是宿主路径。运行器挂它的上一级：只挂运行器目录时，
# 它的上一级在容器里是 docker 为挂载点自建的 root 目录，--out 写在上一级就会被拒。
runner_parent=$(dirname -- "$runner_dir")
mounts="-v $runner_parent:$runner_parent -v $src:$src:ro -v $GOCACHE:$GOCACHE -v $lock:$lock"
out_parent=""
if test -n "$out"; then
    out_parent=$(CDPATH= cd -- "$(dirname -- "$out")" && pwd)
    if test "$out_parent" != "$runner_parent"; then
        mounts="$mounts -v $out_parent:$out_parent"
    fi
fi
# --cidfile 要求文件事先不存在，所以只取一个名字。
cidfile=$(mktemp -u /tmp/quay-run-docker-cid.XXXXXX)
start_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
start_s=$(date +%s)

# 不用 --rm：读完容器的最终状态（是否被 OOM 杀、退出码、结束时刻）再删。docker events 在这台机器上
# 会被别的容器的健康检查事件冲掉，查不回几分钟前的终止事件，不能当死因证据。
docker run --pull=never --init --network none --cgroupns=host \
    --security-opt no-new-privileges \
    --memory=2g --memory-swap=2g --pids-limit=128 \
    --user "$uid:$(id -g)" --cidfile "$cidfile" --workdir /tmp \
    $mounts \
    -e HOME=/tmp -e GOPATH=/tmp/gopath -e GOCACHE="$GOCACHE" \
    -e HTTP_PROXY=http://127.0.0.1:1 -e HTTPS_PROXY=http://127.0.0.1:1 -e ALL_PROXY=http://127.0.0.1:1 -e NO_PROXY= \
    -e http_proxy=http://127.0.0.1:1 -e https_proxy=http://127.0.0.1:1 -e all_proxy=http://127.0.0.1:1 -e no_proxy= \
    "$image" python3 -B "$runner_dir/run_all.py" "$@"
code=$?

end_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
end_s=$(date +%s)
container=$(cat "$cidfile" 2>/dev/null)
rm -f "$cidfile"
state="（没有拿到容器 ID）"
if test -n "$container"; then
    state=$(docker inspect "$container" \
        --format 'oom_killed={{.State.OOMKilled}} exit_code={{.State.ExitCode}} error={{.State.Error}} finished_at={{.State.FinishedAt}}' 2>&1)
    if docker rm -f "$container" >/dev/null 2>&1; then
        state="$state removed=true"
    else
        state="$state removed=false（容器 $container 未能删除，现场保留）"
    fi
fi

if test -n "$launcher_record"; then
{
    printf '{\n'
    printf '  "launcher": "run_docker.sh",\n'
    printf '  "launcher_sha256": "%s",\n' "$(sha "$0")"
    printf '  "runner_sha256": "%s",\n' "$(sha "$runner_dir/run_all.py")"
    printf '  "definitions_sha256": "%s",\n' "$(sha "$runner_dir/mutations.py")"
    printf '  "image": "%s",\n' "$image"
    printf '  "image_id": "%s",\n' "$image_id"
    printf '  "image_tools_sha256": "%s",\n' "$(printf '%s' "$tools" | tr '\n' ';' | sed 's/  / /g')"
    printf '  "container_id": "%s",\n' "$container"
    printf '  "boot_id": "%s",\n' "$(cat /proc/sys/kernel/random/boot_id)"
    printf '  "started_at": "%s",\n' "$start_at"
    printf '  "ended_at": "%s",\n' "$end_at"
    printf '  "seconds": %s,\n' "$((end_s - start_s))"
    printf '  "exit_code": %s,\n' "$code"
    printf '  "container_state": "%s",\n' "$(printf '%s' "$state" | tr '\n' ' ')"
    printf '  "arguments": "%s"\n' "$(printf '%s ' "$@" | sed 's/"/\\"/g')"
    printf '}\n'
} > "$launcher_record.tmp" && mv "$launcher_record.tmp" "$launcher_record"
fi

case $code in
    137|143)
        echo "run_docker.sh: 容器整体结束（退出 $code），运行器没能留下当前编号的逐项证据，其余已落盘；用相同参数加 --resume 续跑。容器状态见 $launcher_record 的 container_state。" >&2 ;;
esac
exit "$code"
