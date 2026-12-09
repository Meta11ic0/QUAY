#!/usr/bin/env python3
"""quay 的验收运行器（S7 版）：在硬限额、不联网的容器里对冻结快照做最终验收，并在宿主机上调度。

用法（先复制到证据目录再运行，tools/ 在冻结范围之内）：
  mkdir <证据目录> && cp -p tools/acceptance/*.py <证据目录>/ && cp -a tools/mutation <证据目录>/mutation
  然后从 <证据目录>/ 运行本文件：
  python3 -B run.py freeze    把仓库里的白名单文件复制到 <证据目录>/source，逐文件记指纹
  python3 -B run.py check     六个阶段：构建、gofmt、vet、全量测试、全量竞态检测、模块校验
  python3 -B run.py mutate    用冻结快照里的 tools/mutation/mutations-s6.json 跑 S6 的 26 项变异

每个阶段起一个容器：内存 2 GiB、swap 0、最多 128 个任务、不联网、以当前用户运行。容器的限额从 docker inspect
读回并断言。每个阶段的 result.json 记命令、退出码、用时、是否超时、外层超时值（outer_timeout）、容器的内存峰值
（memory_peak_bytes）、是否被 OOM 杀，以及超时后 docker kill 的出错信息（kill_error，没有出错时为空）。
因超时被杀的阶段可以没有内存峰值；其余阶段取不到峰值算失败。

宿主路径由环境变量给定：GOMODCACHE（宿主的 Go 模块缓存，只读挂进容器），不给就用 go env GOMODCACHE 的值。
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import time

ROOT = Path(__file__).resolve().parents[2]
EVIDENCE = Path(__file__).resolve().parent
IMAGE = 'golang:1.25.14-bookworm'
PKGS = ['./internal/source/okx', './internal/dataset', './cmd/quay']
S6_DEFINITIONS = 'tools/mutation/mutations-s6.json'
S6_COUNT = 26


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def save(path, obj):
    Path(path).write_text(json.dumps(obj, ensure_ascii=False, indent=2) + '\n')


def modcache():
    value = os.environ.get('GOMODCACHE') or subprocess.check_output(['go', 'env', 'GOMODCACHE'], text=True).strip()
    if not Path(value).is_dir():
        raise RuntimeError('GOMODCACHE 不是目录：' + value)
    return value


def guard():
    """冻结范围之内的 tools/ 不写任何东西：运行器必须从证据目录的副本运行。"""
    if not (ROOT / 'go.mod').is_file() or not (EVIDENCE / 'run.py').is_file():
        raise RuntimeError('运行器的位置不对：它应放在证据目录里，上两级是仓库根')
    if EVIDENCE.resolve() == (ROOT / 'tools/acceptance').resolve():
        raise RuntimeError('不要在 tools/acceptance 下直接运行：先把工具复制到证据目录，从副本运行')
    if EVIDENCE.resolve() == ROOT.resolve():
        raise RuntimeError('证据目录不能是仓库根')
    memory = int(re.search(r'MemAvailable:\s+(\d+)', Path('/proc/meminfo').read_text()).group(1))
    if memory < 3*1024**2:
        raise RuntimeError('可用内存不足 3 GiB，停止调度')


def freeze():
    guard()
    dest = EVIDENCE / 'source'
    if dest.exists():
        raise RuntimeError('source 已存在，禁止覆盖旧快照')
    dest.mkdir()
    paths = [ROOT / n for n in ['go.mod', 'go.sum']]
    for name in ['cmd', 'internal', 'testdata', 'tools']:
        paths.extend(p for p in (ROOT / name).rglob('*') if p.is_file())
    hashes = {}
    for path in sorted(paths):
        if path.is_symlink():
            raise RuntimeError('快照拒绝软链：' + str(path))
        if '__pycache__' in path.parts or path.suffix == '.pyc':
            continue
        rel = path.relative_to(ROOT)
        target = dest / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(path, target)
        hashes[str(rel)] = sha(target)
    save(EVIDENCE / 'source-sha256.json', hashes)
    dirty = subprocess.check_output(['git', 'status', '--porcelain'], cwd=ROOT, text=True).splitlines()
    save(EVIDENCE / 'source-identity.json', {
        'head': subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip(),
        # S7 的改动在最后才提交，冻结时工作区有未提交的改动；快照的身份由逐文件指纹确定，HEAD 只是参考。
        'uncommitted_paths': [line[3:] for line in dirty],
        'boot_id': Path('/proc/sys/kernel/random/boot_id').read_text().strip(),
        'started_utc': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'file_count': len(hashes),
    })


def limited(label, args, source='source', timeout=300):
    guard()
    folder = EVIDENCE / label
    folder.mkdir(parents=True, exist_ok=False)
    cache = EVIDENCE / 'go-cache'
    cache.mkdir(exist_ok=True)
    cidfile = folder / 'container.id'
    peak_file = folder / 'memory.peak'
    # 命令包一层 sh：命令结束后把容器的内存峰值写进挂载的证据目录再以原退出码退出。峰值文件的路径用 $0 传给
    # sh，不拼进脚本串；命令紧跟在路径之后，不加占位参数。
    wrapped = ['sh', '-c', '"$@"; c=$?; cat /sys/fs/cgroup/memory.peak >"$0" 2>/dev/null; exit $c',
               '/work/' + label + '/memory.peak'] + args
    command = ['docker', 'run', '--pull=never', '--init', '--network=none',
               '--security-opt=no-new-privileges', '--memory=2g', '--memory-swap=2g',
               '--pids-limit=128', '--user', f'{os.getuid()}:{os.getgid()}',
               '--cidfile', str(cidfile), '-v', f'{EVIDENCE}:/work',
               '-v', f'{ROOT / "go.mod"}:/identity/go.mod:ro',
               '-v', f'{modcache()}:/gomod:ro',
               '-w', '/work/' + source,
               '-e', 'GOTOOLCHAIN=local', '-e', 'GOMAXPROCS=2',
               '-e', 'GOPROXY=off', '-e', 'GOSUMDB=off',
               '-e', 'GOCACHE=/work/go-cache', '-e', 'GOMODCACHE=/gomod',
               '-e', 'GOPATH=/tmp/gopath', '-e', 'GOFLAGS=-buildvcs=false',
               IMAGE] + wrapped
    started = time.time()
    timed_out, kill_error, code = False, None, None
    with (folder / 'stdout.log').open('wb') as out, (folder / 'stderr.log').open('wb') as err:
        proc = subprocess.Popen(command, stdout=out, stderr=err)
        try:
            try:
                code = proc.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                timed_out = True
                # 先停容器，再杀 docker 客户端；两步各自可能出错，出错只记录。
                try:
                    if cidfile.exists():
                        subprocess.run(['docker', 'kill', cidfile.read_text().strip()], capture_output=True, timeout=20)
                    else:
                        kill_error = '超时的时候还没有拿到容器 ID'
                except (subprocess.TimeoutExpired, OSError) as exc:
                    kill_error = 'docker kill：' + repr(exc)
                try:
                    proc.kill()
                    code = proc.wait(timeout=20)
                except (subprocess.TimeoutExpired, OSError) as exc:
                    kill_error = '；'.join(filter(None, [kill_error, '结束 docker 客户端：' + repr(exc)]))
        finally:
            # 收尾一定做：读容器的最终状态、删容器、写记录。上面任何一步出错，记录里也留着已知的部分。
            inspect = None
            container = cidfile.read_text().strip() if cidfile.exists() else ''
            try:
                if container:
                    raw = subprocess.run(['docker', 'inspect', container], capture_output=True, text=True, timeout=20)
                    (folder / 'docker-inspect.json').write_text(raw.stdout)
                    if raw.returncode == 0:
                        inspect = json.loads(raw.stdout)[0]
            except (subprocess.TimeoutExpired, OSError, ValueError) as exc:
                kill_error = '；'.join(filter(None, [kill_error, 'docker inspect：' + repr(exc)]))
            removed = False
            if container:
                try:
                    removed = subprocess.run(['docker', 'rm', '-f', container], capture_output=True, timeout=20).returncode == 0
                except (subprocess.TimeoutExpired, OSError) as exc:
                    kill_error = '；'.join(filter(None, [kill_error, 'docker rm：' + repr(exc)]))
            peak = None
            if peak_file.exists() and peak_file.read_text().strip().isdigit():
                peak = int(peak_file.read_text().strip())
            record = dict(command=command, exit_code=code, timed_out=timed_out, outer_timeout=timeout,
                          seconds=round(time.time()-started, 3), kill_error=kill_error, container_removed=removed or not container,
                          memory_peak_bytes=peak, peak_missing=peak is None and not timed_out,
                          oom_killed=inspect['State']['OOMKilled'] if inspect else None,
                          memory_limit=inspect['HostConfig']['Memory'] if inspect else None,
                          memory_swap=inspect['HostConfig']['MemorySwap'] if inspect else None,
                          pids_limit=inspect['HostConfig']['PidsLimit'] if inspect else None,
                          network=inspect['HostConfig']['NetworkMode'] if inspect else None)
            save(folder / 'result.json', record)
    print(label, json.dumps({k: record[k] for k in ['exit_code', 'seconds', 'timed_out', 'oom_killed', 'memory_peak_bytes']}), flush=True)
    if inspect:
        assert record['memory_limit'] == 2*1024**3
        assert record['memory_swap'] == record['memory_limit']
        assert record['pids_limit'] == 128 and record['network'] == 'none'
    if not record['container_removed']:
        raise RuntimeError('容器没有删掉：' + container)
    return record


def failed(result):
    """一个阶段是否失败：退出码非 0、超时、被 OOM 杀、kill 出过错、非超时却没有内存峰值。"""
    return (result['exit_code'] != 0 or result['timed_out'] or result['oom_killed'] or result['kill_error'] is not None
            or result['peak_missing'])


def verify_source():
    hashes = json.loads((EVIDENCE / 'source-sha256.json').read_text())
    for rel, expected in hashes.items():
        if sha(EVIDENCE / 'source' / rel) != expected:
            raise RuntimeError('冻结源码已变：' + rel)
    return sha(EVIDENCE / 'source-sha256.json')


def definitions():
    """S6 的 26 项变异定义，从冻结快照里读；读入后核对条数与逐条指纹，不对就退出。"""
    path = EVIDENCE / 'source' / S6_DEFINITIONS
    data = json.loads(path.read_text())
    if len(data) != S6_COUNT:
        raise RuntimeError(f'S6 的变异定义应是 {S6_COUNT} 条，实际 {len(data)} 条')
    seen = set()
    for d in data:
        body = {k: v for k, v in d.items() if k != 'definition_sha256'}
        if hashlib.sha256(json.dumps(body, sort_keys=True).encode()).hexdigest() != d['definition_sha256']:
            raise RuntimeError('定义指纹不符：' + d['id'])
        if d['id'] in seen:
            raise RuntimeError('编号重复：' + d['id'])
        seen.add(d['id'])
    save(EVIDENCE / 'mutation-definitions.json', data)
    save(EVIDENCE / 'mutation-definitions-source.json', {'path': str(path), 'sha256': sha(path), 'count': len(data)})
    return {d['id']: d for d in data}


def check():
    identity = verify_source()
    # 外层超时按阶段取值：全量竞态检测的内层超时 1200 秒，外层取 1500 秒，留出打印超时栈的时间；其余阶段 480 秒。
    steps = [('build', ['go', 'build', '-p=1', '-o', '/work/quay', './cmd/quay'], 480),
             ('format', ['gofmt', '-l', 'cmd', 'internal'], 480),
             ('vet', ['go', 'vet', '-p=1', './...'], 480),
             ('tests', ['go', 'test', '-p=1', '-count=1', '-timeout=120s', './...'], 480),
             ('race', ['go', 'test', '-p=1', '-race', '-count=1', '-timeout=1200s', './...'], 1500),
             ('modules', ['go', 'mod', 'verify'], 480)]
    for label, args, limit in steps:
        result = limited(label, args, timeout=limit)
        if failed(result):
            raise RuntimeError('验收失败：' + label)
        if label == 'format' and (EVIDENCE / label / 'stdout.log').read_text().strip():
            raise RuntimeError('gofmt 有未格式化文件')

    verify_source()
    save(EVIDENCE / 'check-passed.json', {'source_identity': identity, 'binary_sha256': sha(EVIDENCE / 'quay')})


def mutate():
    identity = verify_source()
    passed = json.loads((EVIDENCE / 'check-passed.json').read_text())
    if passed['source_identity'] != identity:
        raise RuntimeError('未变异基线不属于当前源码')
    definitions_by_id = definitions()
    results = []
    for mid, definition in definitions_by_id.items():
        if mid == 'M25':
            results.append(dict(id=mid, status='not_applicable', note='P3 已采纳的行为，由 TestPaperGapReplayPrefixContracts 守护'))
            save(EVIDENCE / 'mutation-results.json', results)
            continue
        copy = EVIDENCE / ('mutant-' + mid)
        shutil.copytree(EVIDENCE / 'source', copy)
        path = copy / definition['path']
        if not path.resolve().is_relative_to(copy.resolve()):
            raise RuntimeError('变异路径逃逸')
        text = path.read_text()
        count = text.count(definition['old'])
        if count != 1:
            results.append(dict(id=mid, status='invalid', matches=count))
            save(EVIDENCE / 'mutation-results.json', results)
            continue
        path.write_text(text.replace(definition['old'], definition['new']))
        status = 'survived'
        no_peak = []
        # 测试阶段三个包各自到内层超时合计约 360 秒，外层 420 秒容得下；构建与 vet 仍是 100 秒。
        for stage, cmd, limit in [('build', ['go', 'build', '-p=1', './cmd/quay'], 100),
                                  ('vet', ['go', 'vet', '-p=1'] + PKGS, 100),
                                  ('test', ['go', 'test', '-p=1', '-count=1', '-timeout=120s'] + PKGS, 420)]:
            result = limited(f'mutation/{mid}/{stage}', cmd, source=copy.name, timeout=limit)
            if result['peak_missing']:
                no_peak.append(stage)
            if result['oom_killed'] or result['kill_error'] is not None or not result['container_removed']:
                status = 'resource'
            elif result['timed_out']:
                status = 'timeout'
            elif result['exit_code'] == 137:
                status = 'resource'
            elif result['exit_code']:
                if stage != 'test':
                    status = 'invalid_' + stage
                else:
                    logs = EVIDENCE / f'mutation/{mid}/{stage}'
                    output = (logs / 'stdout.log').read_text() + (logs / 'stderr.log').read_text()
                    if 'panic: test timed out' in output:
                        status = 'timeout'
                    elif any(s in output for s in ['panic:', 'fatal error:', 'SIGSEGV']):
                        status = 'crash'
                    elif re.search(r'_test.go:\d+:', output) and '--- FAIL:' in output:
                        status = 'killed'
                    else:
                        status = 'unattributed'
            elif result['peak_missing']:
                status = 'invalid_' + stage + '_no_peak'
            if status != 'survived':
                break
        results.append(dict(id=mid, status=status, no_peak=no_peak))
        save(EVIDENCE / 'mutation-results.json', results)
        print(mid, status, flush=True)
        if status in ['resource', 'timeout']:
            raise RuntimeError('资源或超时失败，停止调度')


if __name__ == '__main__':
    p = argparse.ArgumentParser()
    p.add_argument('mode', choices=['freeze', 'check', 'mutate'])
    mode = p.parse_args().mode
    globals()[mode]()
