#!/usr/bin/env python3
"""S6-4 线上验收的启动器。

用法：
  launch.py start <证据目录> live|selftest   在新会话里后台启动 runner，随即返回
  launch.py run   <证据目录> live|selftest   由 start 启动，不要手工运行

runner 在证据目录里留下：
  start.wall / start.uptime  启动 timeout 之前的墙钟（UTC，秒.纳秒）与 uptime（秒）
  command.txt                完整命令行，一项一行
  launch.json                代理环境变量（凭据打码）、证书变量、timeout 进程号、SIGINT 的处置
  paper.stdout / paper.stderr
  timeout.pid                timeout 进程的进程号；轮询它是否退出即可
  exitcode                   timeout 的退出码（--preserve-status，即 quay paper 自己的退出码）
  end.wall / end.uptime      timeout 退出之后的墙钟与 uptime

live     真实录制：timeout --signal=INT --kill-after=30 --preserve-status 900 bin/quay paper --max-bars 6 --out <证据目录>/paper
selftest 同一套启动方式换成会捕获 SIGINT 的占位程序（3 秒后由 timeout 发 SIGINT），文件写在 <证据目录>/selftest/ 下，
         用来证明信号送得到、退出码保得住。停止只用 SIGINT，由 timeout 发给 quay，别的方式都不用。
"""
import json
import os
import re
import signal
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
BIN = ROOT / 'bin' / 'quay'
PROXY_VARS = ['HTTPS_PROXY', 'https_proxy', 'HTTP_PROXY', 'http_proxy', 'ALL_PROXY', 'all_proxy']


def mask(value):
    return re.sub(r'(://)[^/@]*@', r'\1***@', value)


def uptime():
    return float(Path('/proc/uptime').read_text().split()[0])


def sigint_ignored():
    """读 /proc/self/status 的 SigIgn，看第 2 位（SIGINT）是否被忽略。"""
    for line in Path('/proc/self/status').read_text().splitlines():
        if line.startswith('SigIgn:'):
            return bool(int(line.split()[1], 16) & 2)
    return None


def command(evidence, mode):
    prefix = ['timeout', '--signal=INT', '--kill-after=30', '--preserve-status']
    if mode == 'live':
        if (evidence / 'paper').exists():
            sys.exit('%s 已存在' % (evidence / 'paper'))
        return prefix + ['900', str(BIN), 'paper', '--config',
                         str(ROOT / 'testdata' / 'golden' / 'sma-settings.json'), '--max-bars', '6',
                         '--out', str(evidence / 'paper')]
    return prefix + ['3', 'bash', '-c',
                     'trap "echo 占位程序收到 SIGINT; exit 130" INT; sleep 60; echo 没收到信号; exit 7']


def workdir(evidence, mode):
    return evidence / 'selftest' if mode == 'selftest' else evidence


def runner(evidence, mode):
    d = workdir(evidence, mode)
    # 从后台 shell 一路继承下来的 SIGINT 可能是被忽略的；exec 之后被忽略的处置会保留，所以先恢复成默认。
    before = sigint_ignored()
    signal.signal(signal.SIGINT, signal.SIG_DFL)
    cmd = command(evidence, mode)
    env = dict(os.environ)
    for k in ('SSL_CERT_FILE', 'SSL_CERT_DIR'):
        env.pop(k, None)
    facts = {'mode': mode, 'workdir': str(d), 'command': cmd,
             'proxy_env': {k: mask(env[k]) if k in env else None for k in PROXY_VARS},
             'ssl_env': {k: env.get(k) for k in ('SSL_CERT_FILE', 'SSL_CERT_DIR')},
             'sigint_ignored_on_entry': before, 'sigint_ignored_after_reset': sigint_ignored(),
             'setsid': os.getsid(0) == os.getpid()}
    (d / 'command.txt').write_text('\n'.join(cmd) + '\n', encoding='utf-8')
    wall, up = time.time_ns(), uptime()
    (d / 'start.wall').write_text('%d.%09d\n' % divmod(wall, 10**9))
    (d / 'start.uptime').write_text('%.2f\n' % up)
    rc = None
    try:
        with open(d / 'paper.stdout', 'wb') as so, open(d / 'paper.stderr', 'wb') as se:
            p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=so, stderr=se, env=env, cwd=ROOT)
            (d / 'timeout.pid').write_text('%d\n' % p.pid, encoding='utf-8')
            facts['timeout_pid'] = p.pid
            (d / 'launch.json').write_text(json.dumps(facts, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
            rc = p.wait()
    finally:
        wall, up = time.time_ns(), uptime()
        (d / 'end.wall').write_text('%d.%09d\n' % divmod(wall, 10**9))
        (d / 'end.uptime').write_text('%.2f\n' % up)
        if rc is None:
            (d / 'exitcode').write_text('-1\n')
            raise
    (d / 'exitcode').write_text('%d\n' % rc)


def start(evidence, mode):
    d = workdir(evidence, mode)
    d.mkdir(exist_ok=True)
    for stale in ('exitcode', 'start.wall', 'paper', 'paper.stdout'):
        if (d / stale).exists():
            sys.exit('%s 已存在，换新的证据目录' % (d / stale))
    with open(d / 'runner.log', 'ab') as log:
        p = subprocess.Popen([sys.executable, '-B', __file__, 'run', str(evidence), mode],
                             stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
                             start_new_session=True, cwd=ROOT)
    (d / 'runner.pid').write_text('%d\n' % p.pid, encoding='utf-8')
    print('runner 进程号 %d，工作目录 %s' % (p.pid, d))


def main():
    if len(sys.argv) != 4 or sys.argv[1] not in ('start', 'run') or sys.argv[3] not in ('live', 'selftest'):
        sys.exit(__doc__)
    evidence = Path(sys.argv[2]).resolve()
    if not evidence.is_dir():
        sys.exit('证据目录不存在：%s' % evidence)
    {'start': start, 'run': runner}[sys.argv[1]](evidence, sys.argv[3])


if __name__ == '__main__':
    main()
