#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""S4-5 变异清单的说明文字修订：对 mutations.py 施加五处，每处原串必须恰好出现一次。

用法：python3 -I -B patch_notes.py <mutations.py>
只改条目的说明与备注，不改任何变异的编辑；定义修正在 patch_defs.py。
"""
import sys
from pathlib import Path

EDITS = [
    # T17 修正后不再是「按值类型识别」。
    ('"证书错误按值类型识别（永远不命中）"', '"证书错误识别恒假"'),
    # 两个入口等价的条目在标题里标明，与 TS-T2 一致，便于检索。
    ('"元素不是字符串不校验"', '"元素不是字符串不校验【等价，存活】"'),
    ('"清单外的原因码也写 failure.json"', '"清单外的原因码也写 failure.json【等价，存活】"'),
    # 两个等价条目的备注写明依据；结论与守着它的用例见 RECORD 与 README「S4 最终结论」。
    ('由黄金杀死。")',
     '由黄金杀死。入口等价：WalkStrict 拦住 null，数组元素不会是空 token，其它非字符串在 DecodeString '
     '返回同一句列错误，转义字符串两边都由同一解码器处理（RECORD 2026-12-01 三席复核）。")'),
    ('这一条守住判定本身。")',
     '入口等价：收尾函数 fail 的第一句 internalized 已把「非内部错误且原因码不在封闭清单」的 Fault 换成内部错误，'
     '其后各分支保留原因码，所以判定处「非内部错误」必含「原因码在清单内」；FailureJSON 另有同样的校验。'
     '前提与守着它的用例见 README「S4 最终结论」。")'),
]


def main() -> int:
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    path = Path(sys.argv[1])
    text = path.read_text(encoding="utf-8")
    for i, (old, new) in enumerate(EDITS, 1):
        n = text.count(old)
        if n != 1:
            print(f"第 {i} 处: 原串出现 {n} 次（应恰好 1 次）: {old[:60]!r}", file=sys.stderr)
            return 1
        text = text.replace(old, new, 1)
    path.write_text(text, encoding="utf-8")
    print(f"[说明修订] 已写入 {path}: {len(EDITS)} 处")
    return 0


if __name__ == "__main__":
    sys.exit(main())
