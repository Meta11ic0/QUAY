#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""S4-5 变异定义修正：对 mutations.py 施加六处修正，每处原串必须恰好出现一次。

用法：python3 -I -B patch_defs.py <mutations.py>
S4-J29 的修正（替换串补末尾换行）已在此前进清单，这里不涉及。
"""
import sys
from pathlib import Path

EDITS = [
    # T17：按值类型传给 errors.As 会被 go vet 拒绝（invalid）。先做正确的断言再恒假。
    (
        '''        "\\tvar cve tls.CertificateVerificationError\\n\\treturn errors.As(err, &cve)\\n")],
        "裁 5：必须用指针类型。")
''',
        '''        "\\tvar cve *tls.CertificateVerificationError\\n\\treturn errors.As(err, &cve) && false\\n")],
        "裁 5：必须用指针类型。原替换串按值类型传给 errors.As，go vet 拒绝（记为 invalid）；"
        "现在先做正确的断言再恒假，故障仍是「证书错误认不出来」。")
''',
    ),
    # T36：`_ = roots` 让 crypto/tls 不再被使用（invalid）。改成空的 tls.Config。
    (
        '''        WCLIENT, "\\t\\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\\n", "\\t\\t_ = roots\\n")],
        "测试经根证书池信任桩的证书；不生效时所有下载都是证书错误。")
''',
        '''        WCLIENT, "\\t\\tt.TLSClientConfig = &tls.Config{RootCAs: roots}\\n", "\\t\\tt.TLSClientConfig = &tls.Config{}\\n")],
        "测试经根证书池信任桩的证书；不生效时所有下载都是证书错误。"
        "原替换串 `_ = roots` 让 crypto/tls 不再被使用而编译失败（记为 invalid）；空的 tls.Config 用系统根证书，同样不认注入的根。")
''',
    ),
    # O10：原定义改的是完整存证分支的标准句，那里请求数与 meta 份数恒相等（存活）。迁到存证中断的那一句。
    (
        '''    _add("S4-O10", MAIN_AGENT, "S4 证据与消息", "第 2 行的请求数写成 meta 的份数", [(
        FETCH, STATS, STATS.replace("f.progress.attempts, f.rec.Bytes()", "f.rec.Next()-1, f.rec.Bytes()"))],
        "N 是尝试次数；存证中断那次没有 meta，但有请求。")
''',
        '''    EVIDENCE_STATS = "stats := fmt.Sprintf(\\"已发出 %d 次请求，已取得 %d 根；raw/ 的证据不完整，共 %d 字节\\", f.progress.attempts, f.progress.bars, f.rec.Bytes())"
    _add("S4-O10", MAIN_AGENT, "S4 证据与消息", "存证中断时第 2 行的请求数写成 meta 的份数", [(
        FETCH, EVIDENCE_STATS, EVIDENCE_STATS.replace("f.progress.attempts, f.progress.bars", "f.rec.Next()-1, f.progress.bars"))],
        "N 是已发出的尝试次数；存证中断那次没有 meta，但有请求。"
        "原定义改完整存证分支的标准句（raw/ 共 N 次请求），那里请求数与 meta 份数恒相等，首轮存活；迁到存证中断的那一句。")
''',
    ),
    # O13：`case false:` 让 evidenceFailed 未被使用（invalid）。
    (
        '''        "\\tcase false:\\n\\t\\t// 存证中断：raw/ 里只有已经写完的证据，不能说「原始证据已保留」。\\n")],
''',
        '''        "\\tcase evidenceFailed && false:\\n\\t\\t// 存证中断：raw/ 里只有已经写完的证据，不能说「原始证据已保留」。\\n")],
''',
    ),
    # O30：`if false` 让 s 未被使用（invalid）。
    (
        '''"\\t\\tif false {\\n\\t\\t\\treturn false\\n\\t\\t}\\n")],
        "500、502、503、504 应写「最后一次为 504」。")
''',
        '''"\\t\\tif false && s != t.statuses[0] {\\n\\t\\t\\treturn false\\n\\t\\t}\\n")],
        "500、502、503、504 应写「最后一次为 504」。")
''',
    ),
    # U16：去掉主机字符集的判定后 host 不再被使用（invalid）。
    (
        '''        URL, "\\tif _, host, ok := strings.Cut(echo, \\"://\\"); ok && plainHostText(host) {", "\\tif _, host, ok := strings.Cut(echo, \\"://\\"); ok {")],
        "回显只留校验过的协议、主机与端口。")
''',
        '''        URL, "\\tif _, host, ok := strings.Cut(echo, \\"://\\"); ok && plainHostText(host) {", "\\tif _, _, ok := strings.Cut(echo, \\"://\\"); ok {")],
        "回显只留校验过的协议、主机与端口。原替换串留着未使用的 host 而编译失败（记为 invalid）；"
        "可达的输入是空主机而端口不合法（https://:0）：回显只剩协议，主机为空，不回显。")
''',
    ),
]


def main() -> int:
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    path = Path(sys.argv[1])
    text = path.read_text(encoding="utf-8")
    for i, (old, new) in enumerate(EDITS, 1):
        n = text.count(old)
        if n != 1:
            print(f"第 {i} 处: 原串出现 {n} 次（应恰好 1 次）: {old[:80]!r}", file=sys.stderr)
            return 1
        text = text.replace(old, new, 1)
    path.write_text(text, encoding="utf-8")
    print(f"[定义修正] 已写入 {path}: {len(EDITS)} 处")
    return 0


if __name__ == "__main__":
    sys.exit(main())
