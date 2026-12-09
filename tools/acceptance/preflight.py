#!/usr/bin/env python3
"""S6-4 线上验收的启动前检查。只做本地检查，不发起任何连接。

用法：python3 -B preflight.py <证据目录> <标签>
标签是 before 或 after：before 在启动录制之前跑，after 在录制结束之后跑。
结果写成 <证据目录>/preflight-<标签>.txt 与 .json。

代理环境变量只记变量名、是否设置和打码后的值；NO_PROXY、no_proxy 不抄全文，
只记代理解析探针对默认端点的判定。
"""
import hashlib
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path

def project_root():
    """从脚本所在位置向上找含 go.mod 的目录。原件在 out/_s6-accept-tools/，留档副本在证据目录的 tools/ 下，
    层数不同，所以不按固定层数推算。"""
    for p in Path(__file__).resolve().parents:
        if (p / 'go.mod').is_file():
            return p
    sys.exit('找不到项目根目录（向上没有 go.mod）')


ROOT = project_root()
TOOLS = Path(__file__).resolve().parent
BIN = ROOT / 'bin' / 'quay'
ENDPOINT = 'wss://ws.okx.com/ws/v5/business'
PROXY_VARS = ['HTTPS_PROXY', 'https_proxy', 'HTTP_PROXY', 'http_proxy', 'ALL_PROXY', 'all_proxy']


def run(argv, timeout=20):
    """返回 (退出码, 合并后的输出)，跑不起来时退出码为 None。"""
    try:
        p = subprocess.run(argv, capture_output=True, text=True, timeout=timeout, cwd=ROOT)
        return p.returncode, (p.stdout + p.stderr).strip()
    except (OSError, subprocess.TimeoutExpired) as e:
        return None, '%s: %s' % (type(e).__name__, e)


def mask(value):
    return re.sub(r'(://)[^/@]*@', r'\1***@', value)


def uptime():
    return float(Path('/proc/uptime').read_text().split()[0])


def meminfo(key):
    for line in Path('/proc/meminfo').read_text().splitlines():
        if line.startswith(key + ':'):
            return int(line.split()[1])
    return None


def collect(label, evidence):
    out = {'label': label}
    out['wall_ns'] = time.time_ns()
    out['wall_utc'] = time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime()) + '.%09dZ' % (out['wall_ns'] % 10**9)
    out['uptime_s'] = uptime()
    out['boot_id'] = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
    out['kernel'] = os.uname().release
    rc, text = run(['timedatectl', 'show', '-p', 'NTP', '-p', 'NTPSynchronized'])
    out['timedatectl'] = {'exit_code': rc, 'output': text}
    out['proxy_env'] = {k: (mask(os.environ[k]) if k in os.environ else None) for k in PROXY_VARS}
    out['no_proxy'] = {k: ('已设置，长度 %d，不抄全文' % len(os.environ[k]) if k in os.environ else None)
                       for k in ['NO_PROXY', 'no_proxy']}
    out['ssl_env'] = {k: os.environ.get(k) for k in ['SSL_CERT_FILE', 'SSL_CERT_DIR']}
    probe = TOOLS / 'seatproxy' / 'seatproxy'
    if not probe.is_file():
        probe = ROOT / 'out/_s6-accept-tools/seatproxy/seatproxy'
    out['probe_source_sha256'] = hashlib.sha256((TOOLS / 'seatproxy' / 'main.go').read_bytes()).hexdigest()
    out['probe_binary_sha256'] = hashlib.sha256(probe.read_bytes()).hexdigest()
    rc, text = run([str(probe), ENDPOINT, ENDPOINT.replace('wss://', 'https://', 1)])
    out['probe'] = {'exit_code': rc, 'output': text}
    out['binary'] = {'path': str(BIN), 'size': BIN.stat().st_size,
                     'sha256': hashlib.sha256(BIN.read_bytes()).hexdigest()}
    rc, text = run(['git', 'rev-parse', 'HEAD'])
    out['git_head'] = text if rc == 0 else None
    rc, text = run(['git', 'status', '--short'])
    out['git_status'] = text.splitlines() if rc == 0 else None
    rc, text = run([str(BIN), 'version'])
    out['quay_version'] = {'exit_code': rc, 'output': text}
    rc, text = run(['pgrep', '-af', r'bin/quay paper|timeout --signal=INT'])
    out['leftover_processes'] = [] if rc == 1 else (text.splitlines() if rc == 0 else ['pgrep 退出码 %s' % rc])
    out['mem_available_kib'] = meminfo('MemAvailable')
    out['loadavg'] = Path('/proc/loadavg').read_text().split()[:3]
    return out


def render(o):
    lines = []
    w = lines.append
    w('S6-4 线上验收 %s 检查（%s）' % ('启动前' if o['label'] == 'before' else '结束后', o['label']))
    w('墙钟（UTC）        %s' % o['wall_utc'])
    w('墙钟纳秒           %d' % o['wall_ns'])
    w('uptime（秒）       %.2f' % o['uptime_s'])
    w('boot ID            %s' % o['boot_id'])
    w('内核               %s' % o['kernel'])
    w('timedatectl        退出码 %s' % o['timedatectl']['exit_code'])
    for line in o['timedatectl']['output'].splitlines():
        w('    %s' % line)
    for k, v in o['proxy_env'].items():
        w('%-18s %s' % (k + '=', v if v is not None else '<未设置>'))
    for k, v in o['no_proxy'].items():
        w('%-18s %s' % (k + '=', v if v is not None else '<未设置>'))
    for k, v in o['ssl_env'].items():
        w('%-18s %s' % (k + '=', v if v is not None else '<未设置>'))
    w('代理解析探针（不联网；只调用标准库的 http.ProxyFromEnvironment）')
    for line in o['probe']['output'].splitlines():
        w('    %s' % line.strip())
    w('    说明：quay 用的 WebSocket 库在握手前把 wss 改写成 https（coder/websocket v1.8.15 dial.go 的 handshakeRequest），')
    w('    所以适用的是 https 那一行的结果；wss 那一行按原样列出，说明直接按 wss 解析会得到什么。')
    w('二进制             %s' % o['binary']['path'])
    w('    大小 %d 字节，sha256 %s' % (o['binary']['size'], o['binary']['sha256']))
    w('quay version       退出码 %s，输出 %s' % (o['quay_version']['exit_code'], o['quay_version']['output']))
    w('git HEAD           %s' % o['git_head'])
    w('git status --short %d 行' % len(o['git_status'] or []))
    for line in o['git_status'] or []:
        w('    %s' % line)
    w('遗留的录制进程     %s' % (', '.join(o['leftover_processes']) if o['leftover_processes'] else '没有'))
    w('可用内存           %s KiB' % o['mem_available_kib'])
    w('loadavg            %s' % ' '.join(o['loadavg']))
    return '\n'.join(lines) + '\n'


def main():
    if len(sys.argv) != 3 or sys.argv[2] not in ('before', 'after'):
        sys.exit(__doc__)
    evidence, label = Path(sys.argv[1]).resolve(), sys.argv[2]
    if not BIN.is_file():
        sys.exit('找不到二进制：%s' % BIN)
    o = collect(label, evidence)
    (evidence / ('preflight-%s.json' % label)).write_text(
        json.dumps(o, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    (evidence / ('preflight-%s.txt' % label)).write_text(render(o), encoding='utf-8')
    sys.stdout.write(render(o))
    problems = []
    if o['proxy_env'].get('HTTPS_PROXY') is None and o['proxy_env'].get('https_proxy') is None:
        problems.append('HTTPS_PROXY 与 https_proxy 都没有设置，默认端点会直连')
    if '经代理' not in o['probe']['output'].split(ENDPOINT.replace('wss://', 'https://', 1))[-1]:
        problems.append('探针判定 https 端点不经代理')
    if any(v is not None for v in o['ssl_env'].values()):
        problems.append('SSL_CERT_FILE 或 SSL_CERT_DIR 已设置')
    if o['leftover_processes']:
        problems.append('还有遗留的录制或 timeout 进程')
    if o['quay_version']['exit_code'] != 0:
        problems.append('quay version 退出码不是 0')
    if problems:
        sys.stderr.write('启动前检查发现问题：\n' + ''.join('  - %s\n' % p for p in problems))
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
