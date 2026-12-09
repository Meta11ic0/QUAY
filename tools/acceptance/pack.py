#!/usr/bin/env python3
"""S6-4 线上验收的证据打包。

用法：python3 -B pack.py <证据目录>

1. 在证据目录里生成 SHA256SUMS：目录内全部文件的 sha256，路径相对证据目录，按路径排序，不含它自己。
2. 把整个目录打成 tar，放在被打包目录之外（out/<目录名>.tar）；tar 自身的 sha256 写在 tar 之外
   （out/<目录名>.tar.sha256）。
3. 把 tar 解到一个临时目录（out/ 下，核对完即删），在里面用 sha256sum -c 重算清单，记退出码。
结果写到 out/<目录名>.pack.json，并打印。
"""
import hashlib
import json
import subprocess
import sys
from pathlib import Path


def project_root():
    """从脚本所在位置向上找含 go.mod 的目录。原件在 out/_s6-accept-tools/，留档副本在证据目录的 tools/ 下，
    层数不同，所以不按固定层数推算。"""
    for p in Path(__file__).resolve().parents:
        if (p / 'go.mod').is_file():
            return p
    sys.exit('找不到项目根目录（向上没有 go.mod）')




def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def run(argv, cwd=None):
    p = subprocess.run(argv, capture_output=True, text=True, cwd=cwd)
    return p.returncode, (p.stdout + p.stderr).strip()


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    evidence = Path(sys.argv[1]).resolve()
    if not evidence.is_dir() or evidence.parent != project_root() / 'out':
        sys.exit('证据目录须直接位于项目的 out/ 下：%s' % evidence)
    name = evidence.name
    manifest = evidence / 'SHA256SUMS'
    files = sorted(p for p in evidence.rglob('*') if p.is_file() and p != manifest)
    if any(p.is_symlink() for p in evidence.rglob('*')):
        sys.exit('证据目录里有软链，不打包')
    manifest.write_text(''.join('%s  %s\n' % (sha(p), p.relative_to(evidence).as_posix()) for p in files), encoding='utf-8')
    tar = evidence.parent / (name + '.tar')
    digest_file = evidence.parent / (name + '.tar.sha256')
    if tar.exists() or digest_file.exists():
        sys.exit('tar 或它的指纹文件已存在，不覆盖：%s' % tar)
    rc_tar, out_tar = run(['tar', '--sort=name', '--format=gnu', '-C', str(evidence.parent), '-cf', str(tar), name])
    if rc_tar != 0:
        sys.exit('tar 失败：%s' % out_tar)
    digest = sha(tar)
    digest_file.write_text('%s  %s\n' % (digest, tar.name), encoding='utf-8')
    rc_digest, out_digest = run(['sha256sum', '-c', digest_file.name], cwd=evidence.parent)
    scratch = evidence.parent / ('.unpack.' + name)
    scratch.mkdir()
    try:
        rc_unpack, out_unpack = run(['tar', '-C', str(scratch), '-xf', str(tar)])
        rc_check, out_check = run(['sha256sum', '-c', '--quiet', 'SHA256SUMS'], cwd=scratch / name)
        listed = len((scratch / name / 'SHA256SUMS').read_text().splitlines())
    finally:
        subprocess.run(['rm', '-rf', str(scratch)])
    result = {
        'evidence': str(evidence), 'files_in_manifest': len(files), 'manifest_sha256': sha(manifest),
        'tar': str(tar), 'tar_bytes': tar.stat().st_size, 'tar_sha256': digest,
        'exit_codes': {'tar': rc_tar, 'sha256sum_of_tar': rc_digest, 'unpack': rc_unpack, 'sha256sum -c SHA256SUMS': rc_check},
        'sha256sum_c_output': out_check, 'files_checked_after_unpack': listed,
    }
    (evidence.parent / (name + '.pack.json')).write_text(json.dumps(result, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    sys.stdout.write(json.dumps(result, ensure_ascii=False, indent=2) + '\n')
    # 清单不含它自己，所以解包后核对的条目数等于清单里的文件数。
    return 0 if all(v == 0 for v in result['exit_codes'].values()) and listed == len(files) else 1


if __name__ == '__main__':
    sys.exit(main())
