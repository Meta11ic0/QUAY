#!/usr/bin/env python3
"""S6-4 线上验收的核对脚本（S7 修订）。

用法：python3 -B check.py <证据目录>

读取 launch.py 留下的文件与 paper/；replay-1、replay-2 还不存在时用同一个 bin/quay 回放两次
（不显式给 --config，回放默认取父目录 run.json）。然后逐条核对：硬判据不满足时退出 1；标注项只列出，
不影响退出码。结果写成 check.txt 与 check.json。证据目录已经打包（有 SHA256SUMS）时拒绝运行并退出 2；
要复核请先复制一份。

时序约定（引擎 engine.go 第 3、4 步）：成交落在「开盘时刻减去 latency_ms」严格大于信号可用时刻的最早一根。
接收延迟小于 60 秒且没有配置延迟时，可用时刻晚于下一根的开盘，成交落在再下一根的开盘；待单期间的新意向记为
ignored/pending_locked，六根之内成交因此最多两笔，只能是第 4 根开盘买、第 6 根开盘卖。
方案里按位置写的那几条断言只在延迟小于 60 秒且没有配置延迟时核对，否则只标注。

S7 方案 v2.4 第 18 条的修订：
- 金额重算并入：按 DESIGN 5.1 第 3–5 步与 5.2 的表，用整数独立重算订单、成交、净值与摘要，和账本逐字段比较
  （不 import quay 的任何代码）。策略什么时候发信号不重算：订单的集合与目标取自 signals.csv 里 result=accepted
  的行，期末待执行订单的终态按 summary 的 status 推。重算走过的每个类别单独记一行：这次运行有这类实例的
  是硬判据，没有的记「空过」。
- 报告的订单表：读 report.html「订单」标题下的表格，和 orders.csv、fills.csv 逐格比较，两个时刻格解析成
  毫秒再比。orders.csv 零行时，报告里是固定的一句提示才记「空过」。
- 空过明示：一条判据成立、但这次运行里没有它管的对象（没有成交、没有拒单……）时记「空过」，不算检验到。

核对没法继续时一律判「不通过」：中途收尾、证据读不出来都算，不会留下半截的「通过」。
"""
import calendar
import csv
import hashlib
import json
import re
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone
from decimal import Decimal, DecimalException, ROUND_CEILING
from html.parser import HTMLParser
from pathlib import Path

def project_root():
    """从脚本所在位置向上找含 go.mod 的目录。入库的副本在 tools/acceptance/，运行时用的是证据目录里的副本，
    层数不同，所以不按固定层数推算。"""
    for p in Path(__file__).resolve().parents:
        if (p / 'go.mod').is_file():
            return p
    sys.exit('找不到项目根目录（向上没有 go.mod）')


ROOT = project_root()
BIN = ROOT / 'bin' / 'quay'
LEDGERS = ['signals.csv', 'orders.csv', 'fills.csv', 'equity.csv']
LEDGER_HEADERS = {
    'signals.csv': ['source', 'id', 'event_time_ms', 'available_at_ms', 'target_base', 'result', 'reason'],
    'orders.csv': ['source', 'signal_id', 'target_base', 'side', 'qty', 'status', 'reason', 'zero_volume_skips'],
    'fills.csv': ['source', 'signal_id', 'side', 'qty', 'price', 'notional', 'fee', 'modeled_fill_time_ms',
                  'recorded_at_ms', 'cash_after', 'position_after'],
    'equity.csv': ['bar_open_time_ms', 'available_at_ms', 'close', 'cash', 'position', 'equity', 'drawdown'],
}
BARS_HEADER = ['open_time_ms', 'close_time_ms', 'available_at_ms', 'received_at_ms',
               'open', 'high', 'low', 'close', 'volume']
# 清单的 16 个字段在 run.json 里分两处：身份 5 项在顶层，区间与计数 8 项在 dataset 块；bars_sha256 在顶层。
IDENTITY_KEYS = ['source', 'market', 'instrument', 'base_unit', 'quote_unit']
DATASET_KEYS = ['from_ms', 'to_ms', 'row_count', 'time_mode', 'gap_policy', 'missing_count',
                'duplicates_ignored', 'unconfirmed_skipped']
BAR_MS = 60000
PROGRESS = re.compile(r'^quay paper: 已录制第 (\d+)(?:/(\d+))? 根 K 线'
                      r'（开盘 (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)），收盘([前后]) (\d+) 毫秒收到'
                      r'(（本机时钟可能比 OKX 慢）)?$')
SUBSCRIBED = 'quay paper: 已订阅 candle1m BTC-USDT，等待第一根收盘 K 线'
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)

results = []
state = {'complete': False}


def add(kind, name, ok, detail=''):
    results.append({'kind': kind, 'name': name, 'ok': bool(ok), 'detail': str(detail)})


def hard(name, ok, detail='', checked=None):
    """checked 是这条判据实际核对的实例个数（不给就不判断空过）。判据成立而实例是 0 个时记「空过」。"""
    kind = '空过' if checked == 0 and ok else '硬判据'
    add(kind, name, ok, detail)


def vacuous(name, detail=''):
    """一条只管某个分支的判据：这次运行没有走到这个分支。"""
    add('空过', name, True, detail)


def note(name, detail=''):
    add('标注', name, True, detail)


def info(name, detail=''):
    add('记录', name, True, detail)


def rows_of(path):
    with open(path, newline='', encoding='utf-8') as f:
        r = list(csv.reader(f))
    return r[0], [dict(zip(r[0], row)) for row in r[1:]]


def load(path):
    return json.loads(Path(path).read_text(encoding='utf-8'))


def text(path):
    return Path(path).read_text(encoding='utf-8')


def fields(line):
    """把成功输出 `ok out=X mode=… k=v …` 解析成字典（out 的路径里没有空格）。"""
    parts = line.split()
    if not parts or parts[0] != 'ok':
        return None
    out = {}
    for part in parts[1:]:
        if '=' not in part:
            return None
        k, v = part.split('=', 1)
        out[k] = v
    return out


def utc(ms):
    return (EPOCH + timedelta(milliseconds=ms)).strftime('%Y-%m-%dT%H:%M:%SZ')


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def ceil_step(value, step):
    return (value / step).to_integral_value(rounding=ROUND_CEILING) * step


def buy_cost(open_, qty, cfg):
    """与引擎 attempt 的买入校验同一算式：含滑点买价、名义成交额、手续费、所需现金。"""
    price = ceil_step(open_ * (Decimal(10000) + Decimal(cfg['slippage_bps'])) / Decimal(10000),
                      Decimal(cfg['price_step_quote']))
    notional = ceil_step(price * qty, Decimal('0.00000001'))
    fee = ceil_step(notional * Decimal(cfg['fee_bps']) / Decimal(10000), Decimal('0.00000001'))
    return price, notional, fee, notional + fee


def run(argv):
    return subprocess.run(argv, capture_output=True, text=True, cwd=ROOT).returncode


def abort(d, why):
    """核对没法继续：记一条失败再收尾，结论不会是「通过」。"""
    hard('核对跑完了全部条目', False, '没有跑完：%s' % why)
    return finish(d)


# ---- 金额重算（DESIGN 5.1 第 3–5 步、5.2 的表、第 6 节的取整规则）。只用整数，账本的金额是 8 位定点。 ----

SCALE = 10 ** 8
ORDER_COLS = ('signal_id', 'target_base', 'side', 'qty', 'status', 'reason', 'zero_volume_skips')
FILL_COLS = ('signal_id', 'side', 'qty', 'price', 'notional', 'fee', 'modeled_fill_time_ms', 'recorded_at_ms',
             'cash_after', 'position_after')
EQUITY_COLS = ('bar_open_time_ms', 'available_at_ms', 'close', 'cash', 'position', 'equity', 'drawdown')
SUMMARY_COLS = ('final_cash', 'final_position', 'final_equity', 'total_fees', 'return_ratio', 'max_drawdown_ratio',
                'fills_count')
# 重算会走到的类别，按 5.2 的顺序：两个成交方向、六种拒单原因、零量跳过、期末未成交、两个估值分支。
COVERED = [
    ('买入成交', '买价向上取到价格步进，名义成交额与手续费向上取整'),
    ('卖出成交', '卖价向下取到价格步进，卖出名义成交额向下取整，手续费向上取整'),
    ('拒单 below_min_order', '低于最小下单量'),
    ('拒单 insufficient_position', '卖出超过持仓'),
    ('拒单 price_zero', '成交价为 0'),
    ('拒单 notional_zero', '名义成交额为 0'),
    ('拒单 insufficient_cash', '买入现金不足'),
    ('拒单 negative_net_proceeds', '净卖出收入为负'),
    ('零量跳过', '轮到成交而成交量为零时顺延并计数'),
    ('期末未成交', '正常结束时仍在席位的订单记 expired/expired_end'),
    ('回撤大于 0 的行', '回撤＝（峰值−净值）÷峰值，四舍五入到 8 位小数'),
    ('持仓不为 0 的行', '持仓市值＝收盘价×持仓，向下取 8 位小数'),
]


def fixed(value):
    """账本里的 8 位定点数（字符串或整数）变成整数；小数位超过 8 位读不出来。"""
    try:
        v = Decimal(str(value)) * SCALE
    except DecimalException as e:
        raise ValueError('不是数：%r' % (value,)) from e
    if v != v.to_integral_value():
        raise ValueError('超过 8 位小数：%s' % value)
    return int(v)


def fmt(n):
    sign = '-' if n < 0 else ''
    n = abs(n)
    return '%s%d.%08d' % (sign, n // SCALE, n % SCALE)


def ceil_div(a, b):
    return -((-a) // b)


def round_ratio(num, den):
    """四舍五入到 8 位小数（恰好一半时远离零），结果是 8 位定点的整数。"""
    sign = -1 if (num < 0) != (den < 0) else 1
    num, den = abs(num), abs(den)
    return sign * ((num * SCALE * 2 + den) // (2 * den))


def recalc(bars, cfg, accepted, completed):
    """独立重算一次运行的账本。bars 每行的 open_time_ms、available_at_ms、open、close、volume 已是整数（金额为
    8 位定点）；accepted 是 signals.csv 里 result=accepted 的行，按行序；completed 说明运行是否正常结束，决定
    期末待执行订单的终态（中断收尾是 cancelled/session_interrupted）。
    返回 fills、orders、equity（字符串元组，按账本的列序）、summary 与 covered（走过的类别及实例数）。
    """
    cash = fixed(cfg['initial_cash'])
    initial = cash
    pos, fees = 0, 0
    step_q, min_q = fixed(cfg['price_step_quote']), fixed(cfg['min_order_base'])
    fee_bps, slip, lat = cfg['fee_bps'], cfg['slippage_bps'], cfg['latency_ms']
    if not all(isinstance(v, int) for v in (fee_bps, slip, lat)) or step_q <= 0:
        raise ValueError('配置里的 fee_bps、slippage_bps、latency_ms 应是整数，price_step_quote 应为正')
    pend = [{'signal_id': r['id'], 'available': int(r['available_at_ms']), 'target': fixed(r['target_base']),
             'side': '', 'qty': 0, 'skips': 0, 'status': '', 'reason': ''} for r in accepted]
    fills, equity = [], []
    covered = dict.fromkeys((k for k, _ in COVERED), 0)
    peak, max_dd, eq = cash, 0, cash
    cur, nxt = None, 0                  # 当前占席的订单；下一个待入场的下标
    for b in bars:
        # 第 3 步：开盘模拟成交。开盘时刻减去延迟之后严格大于可用时刻；成交量为零只计数、顺延。
        if cur is not None and b['open_time_ms'] - lat > cur['available']:
            if b['volume'] <= 0:
                cur['skips'] += 1
                covered['零量跳过'] += 1
            else:
                o, qty = cur, cur['qty']
                if o['side'] == 'buy':
                    price = ceil_div(b['open'] * (10000 + slip), 10000 * step_q) * step_q
                    notional = ceil_div(price * qty, SCALE)            # 买入向上取 8 位小数
                    fee = ceil_div(notional * fee_bps, 10000)          # 手续费一律向上
                    if qty < min_q:
                        why = 'below_min_order'
                    elif price == 0:
                        why = 'price_zero'
                    elif notional == 0:
                        why = 'notional_zero'
                    elif notional + fee > cash:
                        why = 'insufficient_cash'
                    else:
                        why = ''
                else:
                    price = b['open'] * (10000 - slip) // (10000 * step_q) * step_q
                    notional = price * qty // SCALE                    # 卖出向下取 8 位小数
                    fee = ceil_div(notional * fee_bps, 10000)          # 手续费一律向上
                    if qty < min_q:
                        why = 'below_min_order'
                    elif qty > pos:
                        why = 'insufficient_position'
                    elif price == 0:
                        why = 'price_zero'
                    elif notional == 0:
                        why = 'notional_zero'
                    elif notional - fee < 0:
                        why = 'negative_net_proceeds'
                    else:
                        why = ''
                if why:
                    o['status'], o['reason'] = 'rejected', why
                    covered['拒单 ' + why] += 1
                elif o['side'] == 'buy':
                    cash, pos, fees = cash - notional - fee, pos + qty, fees + fee
                    o['status'] = 'filled'
                    covered['买入成交'] += 1
                    fills.append((o['signal_id'], 'buy', fmt(qty), fmt(price), fmt(notional), fmt(fee),
                                  str(b['open_time_ms']), str(b['available_at_ms']), fmt(cash), fmt(pos)))
                else:
                    cash, pos, fees = cash + notional - fee, pos - qty, fees + fee
                    o['status'] = 'filled'
                    covered['卖出成交'] += 1
                    fills.append((o['signal_id'], 'sell', fmt(qty), fmt(price), fmt(notional), fmt(fee),
                                  str(b['open_time_ms']), str(b['available_at_ms']), fmt(cash), fmt(pos)))
                cur = None
        # 第 4 步：推进到本根可用时刻，可用时刻不晚于它的下一个意向进入席位；方向与数量此时确定。
        if cur is None and nxt < len(pend) and pend[nxt]['available'] <= b['available_at_ms']:
            cur = pend[nxt]
            nxt += 1
            qty = cur['target'] - pos
            cur['side'] = 'buy' if qty > 0 else ('sell' if qty < 0 else '')
            cur['qty'] = abs(qty)
            if qty == 0:     # 目标等于当前仓位的意向在入口记 unchanged，不会是 accepted；出现即是账本不符。
                cur['status'], cur['reason'] = 'unchanged', 'target_equals_position'
                cur = None
        # 第 5 步：以本根收盘价估值。持仓市值向下取 8 位小数；历史最高净值从初始现金起算。
        mv = b['close'] * pos // SCALE
        if pos:
            covered['持仓不为 0 的行'] += 1
        eq = cash + mv
        if eq < peak:
            if peak <= 0:
                raise ValueError('峰值不是正数，算不出回撤')
            dd = round_ratio(peak - eq, peak)
            covered['回撤大于 0 的行'] += 1
        else:
            peak, dd = eq, 0
        max_dd = max(max_dd, dd)
        equity.append((str(b['open_time_ms']), str(b['available_at_ms']), fmt(b['close']), fmt(cash), fmt(pos), fmt(eq), fmt(dd)))
    if cur is not None:                 # 结束时仍在席位
        if completed:
            cur['status'], cur['reason'] = 'expired', 'expired_end'
            covered['期末未成交'] += 1
        else:
            cur['status'], cur['reason'] = 'cancelled', 'session_interrupted'
    return {
        'fills': fills, 'equity': equity, 'covered': covered,
        'orders': [(o['signal_id'], fmt(o['target']), o['side'], fmt(o['qty']) if o['side'] else '',
                    o['status'], o['reason'], str(o['skips'])) for o in pend],
        'summary': {'final_cash': fmt(cash), 'final_position': fmt(pos), 'final_equity': fmt(eq), 'total_fees': fmt(fees),
                    'return_ratio': fmt(round_ratio(eq - initial, initial)), 'max_drawdown_ratio': fmt(max_dd),
                    'fills_count': len(fills)},
    }


def recalc_run(run_dir, bars, completed):
    """读运行目录（run.json、signals.csv、orders.csv、fills.csv、equity.csv、summary.json），重算后逐项比较。
    返回 (want, bad)：want 是重算结果；bad 以账本为键，值是不符的描述，全部相符时各项都是空表。
    文件读不出来、表头缺列、金额超过 8 位小数时抛 OSError、KeyError 或 ValueError。
    """
    cfg = load(run_dir / 'run.json')['config']
    _, sig = rows_of(run_dir / 'signals.csv')
    ints = [dict(open_time_ms=int(r['open_time_ms']), available_at_ms=int(r['available_at_ms']),
                 open=fixed(r['open']), close=fixed(r['close']), volume=fixed(r['volume'])) for r in bars]
    want = recalc(ints, cfg, [s for s in sig if s['result'] == 'accepted'], completed)
    bad = {name: [] for name in ('fills.csv', 'orders.csv', 'equity.csv', 'summary')}
    for name, key, cols in (('fills.csv', 'fills', FILL_COLS), ('orders.csv', 'orders', ORDER_COLS),
                            ('equity.csv', 'equity', EQUITY_COLS)):
        got = [tuple(r[c] for c in cols) for r in rows_of(run_dir / name)[1]]
        if len(want[key]) != len(got):
            bad[name].append('行数：重算 %d 行，账本 %d 行' % (len(want[key]), len(got)))
        for i, (w, g) in enumerate(zip(want[key], got), 1):
            if w != g:
                bad[name].append('第 %d 行：%s' % (i, '；'.join(
                    '%s 重算 %s、账本 %s' % (c, a, b) for c, a, b in zip(cols, w, g) if a != b) or '列数不同'))
    doc = load(run_dir / 'summary.json')
    for c in SUMMARY_COLS:
        if want['summary'][c] != doc.get(c) or type(want['summary'][c]) is not type(doc.get(c)):
            bad['summary'].append('%s 重算 %r、账本 %r' % (c, want['summary'][c], doc.get(c)))
    return want, bad


# ---- 报告的订单表（internal/report/tables.go 的 orderTable）。释义按 DESIGN 的枚举表另抄一份，不从报告里取。 ----

DASH = '—'
ORDERS_NOTE = '本次运行没有进入待执行席位的信号。'
SIDE_TEXT = {'buy': '买入', 'sell': '卖出'}
STATUS_TEXT = {'filled': '已成交', 'rejected': '已拒绝', 'cancelled': '已取消', 'expired': '已过期'}
REASON_TEXT = {'below_min_order': '低于最小下单量', 'insufficient_position': '持仓不足', 'price_zero': '成交价为零',
               'notional_zero': '名义额为零', 'insufficient_cash': '现金不足', 'negative_net_proceeds': '净收入为负',
               'gap_cancelled': '因缺口取消', 'session_interrupted': '因会话中断取消', 'expired_end': '期末未成交'}
TIME_CELLS = (11, 12)                 # 模拟成交时刻、记录时刻两列的位置（从 0 数）
TIME_CELL = re.compile(r'^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(\.\d{3})?Z$')


def explain(texts, code):
    """与报告同一规则：留空的码是占位符，认识的码写成「释义（码）」，不认识的码原样写出。"""
    return DASH if code == '' else (texts[code] + '（' + code + '）' if code in texts else code)


def order_headers(base, unit):
    return ['来源', '信号 ID', '方向', '目标仓位（%s）' % base, '数量（%s）' % base, '状态', '原因', '零量跳过',
            '成交价（%s）' % unit, '名义额（%s）' % unit, '手续费（%s）' % unit, '模拟成交时刻（UTC）', '记录时刻（UTC）',
            '成交后现金（%s）' % unit, '成交后持仓（%s）' % base]


def order_rows(orders, fills):
    """由账本推出订单表应有的各行。成交七格只在有同一来源、同一信号的成交时才有；两个时刻格先放毫秒整数。"""
    by_key = {}
    for f in fills:
        by_key.setdefault((f['source'], f['signal_id']), f)
    rows = []
    for o in orders:
        row = [o['source'], o['signal_id'], explain(SIDE_TEXT, o['side']), o['target_base'], o['qty'],
               explain(STATUS_TEXT, o['status']), explain(REASON_TEXT, o['reason']), o['zero_volume_skips']]
        f = by_key.get((o['source'], o['signal_id']))
        if f is None:
            row += [DASH] * 7
        else:
            row += [f['price'], f['notional'], f['fee'], int(f['modeled_fill_time_ms']), int(f['recorded_at_ms']),
                    f['cash_after'], f['position_after']]
        rows.append(row)
    return rows


def cell_ms(cell):
    """报告里的时刻格（整秒不带毫秒，否则三位毫秒）解析成纪元毫秒；格式不对返回 None。"""
    if not TIME_CELL.match(cell):
        return None
    try:
        whole = calendar.timegm(time.strptime(cell[:19], '%Y-%m-%dT%H:%M:%S')) * 1000
    except ValueError:
        return None
    return whole + (int(cell[20:23]) if len(cell) > 20 else 0)


def report_problems(table, orders, fills, base, unit):
    """订单表与账本的不符之处：表的 id、标题、表头，再逐行逐格（时刻格按毫秒比较）。"""
    out = []
    if table['id'] != 'orders':
        out.append('表的 id 是 %r，应为 orders' % table['id'])
    if table['caption'] != '订单（%d 行）' % len(orders):
        out.append('标题是 %r，应为「订单（%d 行）」' % (table['caption'], len(orders)))
    headers = order_headers(base, unit)
    if table['headers'] != headers:
        out.append('表头是 %r，应为 %r' % (table['headers'], headers))
    want, rows = order_rows(orders, fills), table['rows']
    if len(rows) != len(want):
        out.append('数据行 %d 行，账本是 %d 张订单' % (len(rows), len(want)))
    for i, (w, g) in enumerate(zip(want, rows), 1):
        if len(g) != len(w):
            out.append('第 %d 行有 %d 格，应为 %d 格：%r' % (i, len(g), len(w), g))
            continue
        for col, (a, b) in enumerate(zip(w, g)):
            if col in TIME_CELLS and type(a) is int:
                got = cell_ms(b)
                if got is None:
                    out.append('第 %d 行第 %d 格 %r 不是时刻' % (i, col + 1, b))
                elif got != a:
                    out.append('第 %d 行第 %d 格：报告 %s（%d 毫秒），账本 %d 毫秒' % (i, col + 1, b, got, a))
            elif a != b:
                out.append('第 %d 行第 %d 格：报告 %r，账本 %r' % (i, col + 1, b, a))
    return out


class ReportParser(HTMLParser):
    """只取报告里的 h2 标题、表格（id、标题、表头、数据行）和 muted 段落，按文档里的先后次序排成一列。"""

    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.items, self.h2, self.table, self.row, self.part, self.muted = [], None, None, None, None, None

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        if tag == 'h2':
            self.h2 = ''
        elif tag == 'table':
            self.table, self.part, self.row = {'id': a.get('id') or '', 'caption': '', 'headers': [], 'rows': []}, None, None
        elif self.table is not None and tag == 'caption':
            self.part = ['caption']
        elif self.table is not None and tag == 'tr':
            self.row = []
        elif self.table is not None and tag in ('th', 'td'):
            self.part = [tag]
        elif tag == 'p' and self.table is None and 'muted' in (a.get('class') or '').split():
            self.muted = ''

    def handle_endtag(self, tag):
        if tag == 'h2' and self.h2 is not None:
            self.items.append(('h2', self.h2.strip()))
            self.h2 = None
        elif tag == 'table' and self.table is not None:
            self.items.append(('table', self.table))
            self.table, self.part, self.row = None, None, None
        elif tag == 'caption' and self.part is not None and self.part[0] == 'caption':
            self.table['caption'] = ''.join(self.part[1:]).strip()
            self.part = None
        elif tag in ('th', 'td') and self.part is not None and self.part[0] == tag:
            if self.row is None:
                self.row = []
            self.row.append((tag, ''.join(self.part[1:]).strip()))
            self.part = None
        elif tag == 'tr' and self.row is not None:
            if self.row and all(cell_tag == 'th' for cell_tag, _ in self.row):
                self.table['headers'] = [t for _, t in self.row]
            else:
                self.table['rows'].append([t for _, t in self.row])
            self.row = None
        elif tag == 'p' and self.muted is not None:
            self.items.append(('muted', self.muted.strip()))
            self.muted = None

    def handle_data(self, data):
        if self.h2 is not None:
            self.h2 += data
        if self.part is not None:
            self.part.append(data)
        if self.muted is not None:
            self.muted += data


def order_section(path):
    """报告「订单」标题下的内容：('table', 表)、('note', 段落文字) 或 ('none', 说明)。"""
    parser = ReportParser()
    parser.feed(text(path))
    parser.close()
    items = parser.items
    start = next((i for i, it in enumerate(items) if it[0] == 'h2' and it[1] == '订单'), None)
    if start is None:
        return 'none', '报告里没有「订单」标题'
    for it in items[start + 1:]:
        if it[0] == 'h2':
            break
        if it[0] == 'table':
            return 'table', it[1]
        if it[0] == 'muted':
            return 'note', it[1]
    return 'none', '「订单」标题下既没有表格，也没有提示'


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    d = Path(sys.argv[1]).resolve()
    paper, cap = d / 'paper', d / 'paper' / 'capture'
    if (d / 'SHA256SUMS').exists():
        sys.stderr.write('证据目录已经打包（有 SHA256SUMS），不在这里重跑；要复核请先复制一份，或只用 sha256sum -c 核对清单\n')
        sys.exit(2)                      # 2 表示脚本没有核对，与「不通过」的 1 区分
    for stale in ('check.txt', 'check.json'):
        if (d / stale).exists():
            (d / stale).unlink()          # 先清掉上一次的结论，中途崩了也不会留下旧的「通过」

    # 一、退出码与状态。
    if not (d / 'exitcode').exists():
        return abort(d, 'runner 没有留下退出码，录制可能还在进行或 runner 异常退出')
    code = text(d / 'exitcode').strip()
    hard('录制进程退出码为 0', code == '0', 'exitcode=%s' % code)
    missing = [n for n in ('start.wall', 'end.wall', 'start.uptime', 'end.uptime', 'command.txt', 'paper.stdout', 'paper.stderr')
               if not (d / n).exists()]
    if missing:
        return abort(d, '证据目录里缺少：%s' % '、'.join(missing))
    hard('paper 目录里没有 failure.json', not (paper / 'failure.json').exists())
    start_wall, end_wall = float(text(d / 'start.wall')), float(text(d / 'end.wall'))
    start_up, end_up = float(text(d / 'start.uptime')), float(text(d / 'end.uptime'))
    info('会话时长', '%.3f 秒（%.3f 至 %.3f，UTC）' % (end_wall - start_wall, start_wall, end_wall))
    drift = (end_wall - start_wall) - (end_up - start_up)
    note('墙钟差减 uptime 差', '%.3f 秒%s' % (drift, '' if abs(drift) < 1 else '（偏差超过 1 秒，录制期间墙钟可能被调整）'))
    info('启动命令', ' '.join(text(d / 'command.txt').splitlines()))
    launch = load(d / 'launch.json') if (d / 'launch.json').exists() else {}
    info('启动器记录', json.dumps(launch, ensure_ascii=False))

    try:
        summary = load(paper / 'summary.json')
    except (OSError, ValueError) as e:
        return abort(d, 'paper/summary.json 读不出来：%s' % e)
    hard('paper 的 summary.json 为 completed/max_bars_reached',
         summary.get('status') == 'completed' and summary.get('stop_reason') == 'max_bars_reached',
         '%s/%s' % (summary.get('status'), summary.get('stop_reason')))
    out_lines = text(d / 'paper.stdout').splitlines()
    err_lines = text(d / 'paper.stderr').splitlines()
    hard('录制期间 stdout 只有一行（成功行在最后，录制中不写 stdout）', len(out_lines) == 1, repr(out_lines))
    pf = fields(out_lines[0]) if out_lines else None
    hard('成功行能解析且 mode=paper', pf is not None and pf.get('mode') == 'paper', repr(out_lines))
    pf = pf or {}
    info('成功输出', out_lines[0] if out_lines else '')

    # 二、清单与 bars.csv。
    try:
        manifest = load(cap / 'dataset.json')
        bh, bars = rows_of(cap / 'bars.csv')
    except (OSError, ValueError, KeyError) as e:
        return abort(d, '清单或 bars.csv 读不出来：%s' % e)
    hard('清单为 completed/max_bars_reached',
         manifest.get('capture_status') == 'completed' and manifest.get('stop_reason') == 'max_bars_reached',
         '%s/%s' % (manifest.get('capture_status'), manifest.get('stop_reason')))
    hard('清单 row_count=6 且 bars.csv 恰有 6 行', manifest.get('row_count') == 6 and len(bars) == 6,
         'row_count=%s，数据行 %d' % (manifest.get('row_count'), len(bars)))
    hard('清单 to_ms − from_ms = 360000', manifest.get('to_ms', 0) - manifest.get('from_ms', 0) == 360000,
         '%s − %s' % (manifest.get('to_ms'), manifest.get('from_ms')))
    hard('清单 missing_count=0', manifest.get('missing_count') == 0, manifest.get('missing_count'))
    digest = sha(cap / 'bars.csv')
    hard('清单指纹等于 bars.csv 的 sha256', manifest.get('bars_sha256') == digest, digest)
    hard('bars.csv 表头', bh == BARS_HEADER, ','.join(bh))
    info('duplicates_ignored / unconfirmed_skipped', '%s / %s' % (manifest.get('duplicates_ignored'), manifest.get('unconfirmed_skipped')))
    hard('成功行的 duplicates_ignored、unconfirmed_skipped 等于清单',
         pf.get('duplicates_ignored') == str(manifest.get('duplicates_ignored')) and
         pf.get('unconfirmed_skipped') == str(manifest.get('unconfirmed_skipped')),
         '成功行 %s / %s' % (pf.get('duplicates_ignored'), pf.get('unconfirmed_skipped')))

    if len(bars) < 2:
        return abort(d, 'bars.csv 只有 %d 行数据，至少要有两行才能核对起止与相邻间隔' % len(bars))
    for row in bars:
        for k in BARS_HEADER[:4]:
            row[k] = int(row[k])
    opens = [row['open_time_ms'] for row in bars]
    index = {o: i + 1 for i, o in enumerate(opens)}            # 开盘时刻 → 第几根
    avail = {row['open_time_ms']: row['available_at_ms'] for row in bars}
    by_open = {row['open_time_ms']: row for row in bars}

    # 三、时间断言。硬判据四条，负延迟只标注。
    start_ms, end_ms = start_wall * 1000, end_wall * 1000
    hard('首行开盘不早于进程启动时刻减 60 秒', opens[0] >= start_ms - BAR_MS,
         '首行开盘 %s，启动时刻 %.0f，差 %.0f 毫秒' % (opens[0], start_ms, opens[0] - start_ms))
    hard('末行收盘不晚于进程结束时刻加 60 秒', bars[-1]['close_time_ms'] <= end_ms + BAR_MS,
         '末行收盘 %s，结束时刻 %.0f，差 %.0f 毫秒' % (bars[-1]['close_time_ms'], end_ms, bars[-1]['close_time_ms'] - end_ms))
    hard('相邻两行开盘相差 60000', all(b - a == BAR_MS for a, b in zip(opens, opens[1:])))
    hard('每行 close_time_ms − open_time_ms = 60000', all(r['close_time_ms'] - r['open_time_ms'] == BAR_MS for r in bars))
    hard('每行 received_at_ms − close_time_ms < 120000',
         all(r['received_at_ms'] - r['close_time_ms'] < 120000 for r in bars))
    lat = [r['received_at_ms'] - r['close_time_ms'] for r in bars]
    negatives = [i for i, v in enumerate(lat) if v < 0]
    if negatives:
        note('接收延迟', '六个数值（毫秒）：%s' % lat)
        note('负延迟', '第 %s 行为负（%s）；帧总在真实收盘之后到达，差值为负只可能是本机时钟落后于 OKX。'
             '本机时钟落后于 OKX 至少约 %d 毫秒（真实落后量还要加上当时的接收延迟）。'
             '此时可用时刻取收盘时刻、成交条件按相等排除，回测语义不变。'
             % ('、'.join(str(i + 1) for i in negatives), [lat[i] for i in negatives], -min(lat[i] for i in negatives)))
    else:
        note('接收延迟', '六个数值（毫秒）：%s' % lat)
    ok = True
    prev = 0
    for row in bars:
        want = max(row['received_at_ms'], row['close_time_ms'], prev)
        ok = ok and row['available_at_ms'] == want
        prev = row['available_at_ms']
    hard('available_at_ms 等于接收、收盘、上一行可用三者的最大值', ok, checked=len(bars))

    # 四、raw/。
    raw_dir = cap / 'raw'
    names = sorted(p.name for p in raw_dir.iterdir()) if raw_dir.is_dir() else []
    hard('raw/ 文件名从 000001.json 起连续', names == ['%06d.json' % i for i in range(1, len(names) + 1)], ','.join(names[:8]),
         checked=len(names))
    frames_with, hits, covered, bad = 0, 0, set(), []
    for name in names:
        try:
            obj, frame = load(raw_dir / name), None
            frame = json.loads(obj['body'])
        except (OSError, ValueError, KeyError) as e:
            bad.append('%s 解析失败：%s' % (name, e))
            continue
        hit = False
        for item in frame.get('data', []):
            if len(item) < 9 or str(item[8]) != '1':
                continue
            bar = by_open.get(int(item[0]))
            if bar is None:
                continue
            hit = True
            hits += 1
            covered.add(int(item[0]))
            # OKX 的价格不带尾零（46990.8），bars.csv 是 8 位定点（46990.80000000），按数值比较。
            if [Decimal(bar[k]) for k in ('open', 'high', 'low', 'close', 'volume')] != [Decimal(str(x)) for x in item[1:6]]:
                bad.append('%s 的行与 bars.csv 的 OHLCV 数值不同' % name)
            if int(obj['received_at_ms']) != bar['received_at_ms']:
                bad.append('%s 两处的 received_at_ms 不同（%s 与 %d）' % (name, obj['received_at_ms'], bar['received_at_ms']))
        frames_with += int(hit)
    hard('raw/ 没有对不上的地方', not bad, '; '.join(bad), checked=hits)
    info('raw/ 文件数', '%d（含已接受根的帧数 %d；一帧多行时少于 6）' % (len(names), frames_with))
    hard('raw/ 文件数等于含已接受根的帧数', len(names) == frames_with and frames_with > 0)
    hard('每根已接受的 K 线都能在某个 raw 正文里找到同开盘时刻、confirm 为 1 的同一行',
         covered == set(opens), '没找到的：%s' % sorted(set(opens) - covered))

    # 五、stderr 的进度行。
    progress, subscribed, other = [], 0, []
    for line in err_lines:
        if line == SUBSCRIBED:
            subscribed += 1
        else:
            m = PROGRESS.match(line)
            if m:
                progress.append(m)
            else:
                other.append(line)
    hard('stderr 只有进度行与已订阅行', not other, repr(other))
    hard('进度行数等于 bars.csv 的数据行数', len(progress) == len(bars), '%d 与 %d' % (len(progress), len(bars)))
    ok, detail = True, []
    for i, (m, row) in enumerate(zip(progress, bars), 1):
        delay = row['received_at_ms'] - row['close_time_ms']
        want = ('前', -delay, '（本机时钟可能比 OKX 慢）') if delay < 0 else ('后', delay, '')
        good = (int(m.group(1)) == i and m.group(2) == '6' and m.group(3) == utc(row['open_time_ms'])
                and (m.group(4), int(m.group(5)), m.group(6) or '') == want)
        if not good:
            ok = False
            detail.append('第 %d 行 %r' % (i, m.group(0)))
    hard('进度行与 bars.csv 逐行对应（序号、开盘时刻、接收延迟的数值；不断言非负）', ok, '; '.join(detail), checked=len(bars))
    info('已订阅行数', '%d（等于确认被接受的连接数，正常是 1）' % subscribed)
    hard('已订阅行至少一行', subscribed >= 1)
    info('stderr 原文', '\n'.join(err_lines))

    # 六、回放两次。
    codes, lines, made = {}, {}, []
    for name in ('replay-1', 'replay-2'):
        target = d / name
        if not target.exists():
            made.append(name)
            try:
                with open(d / (name + '.stdout'), 'wb') as so, open(d / (name + '.stderr'), 'wb') as se:
                    codes[name] = subprocess.run([str(BIN), 'backtest', '--capture', str(cap), '--out', str(target)],
                                                 stdout=so, stderr=se, cwd=ROOT).returncode
            except OSError as e:
                return abort(d, '回放没能启动（%s）：%s' % (BIN, e))
            (d / (name + '.exitcode')).write_text('%d\n' % codes[name], encoding='utf-8')
        else:
            codes[name] = int(text(d / (name + '.exitcode')))
        hard('%s 退出码为 0' % name, codes[name] == 0,
             '退出码 %s，stdout=%r stderr=%r' % (codes[name], text(d / (name + '.stdout'))[:300], text(d / (name + '.stderr'))[:300]))
        if codes[name] != 0 or not (d / name / 'run.json').exists():
            return abort(d, '%s 没有产出 run.json（退出码 %s），后面读回放目录的条目无从核对' % (name, codes[name]))
        lines[name] = text(d / (name + '.stdout')).splitlines()
        hard('%s 的 stderr 为空、stdout 只有一行' % name,
             text(d / (name + '.stderr')) == '' and len(lines[name]) == 1)
    if made:
        info('本次生成回放目录用的二进制', '%s sha256=%s（%s）' % (BIN, sha(BIN), '、'.join(made)))
    for name in LEDGERS:
        rc = run(['cmp', str(paper / name), str(d / 'replay-1' / name)])
        hard('cmp paper/%s 与 replay-1/%s' % (name, name), rc == 0, '退出码 %d' % rc)
    for name in LEDGERS:
        rc = run(['cmp', str(d / 'replay-1' / name), str(d / 'replay-2' / name)])
        hard('cmp replay-1/%s 与 replay-2/%s' % (name, name), rc == 0, '退出码 %d' % rc)
    rc = run(['diff', '-r', str(d / 'replay-1'), str(d / 'replay-2')])
    hard('两个回放目录 diff -r', rc == 0, '退出码 %d' % rc)
    rl = fields(lines['replay-1'][0]) if len(lines['replay-1']) == 1 else None
    hard('回放成功行带 mode=strategy、capture_status=completed、capture_stop=max_bars_reached',
         rl is not None and rl.get('mode') == 'strategy' and rl.get('capture_status') == 'completed'
         and rl.get('capture_stop') == 'max_bars_reached', repr(lines['replay-1']))
    rl = rl or {}
    hard('两行成功输出的 bars、signals、fills、final_equity 相同',
         all(pf.get(k) == rl.get(k) for k in ('bars', 'signals', 'fills', 'final_equity')),
         'paper %s / 回放 %s' % ([pf.get(k) for k in ('bars', 'signals', 'fills', 'final_equity')],
                                 [rl.get(k) for k in ('bars', 'signals', 'fills', 'final_equity')]))

    # 七、run.json。
    prun, rrun = load(paper / 'run.json'), load(d / 'replay-1' / 'run.json')
    hard('回放 run.json 的 capture_status=completed、stop_reason=max_bars_reached',
         rrun.get('capture_status') == 'completed' and rrun.get('stop_reason') == 'max_bars_reached',
         '%s/%s' % (rrun.get('capture_status'), rrun.get('stop_reason')))
    for label, doc in (('paper', prun), ('回放', rrun)):
        got = dict(doc, **doc.get('dataset', {}))
        hard('%s run.json 的身份字段、dataset 块与 bars_sha256 等于清单' % label,
             all(got.get(k) == manifest.get(k) for k in IDENTITY_KEYS + DATASET_KEYS + ['bars_sha256']),
             '; '.join('%s：%s 与 %s' % (k, got.get(k), manifest.get(k))
                       for k in IDENTITY_KEYS + DATASET_KEYS + ['bars_sha256'] if got.get(k) != manifest.get(k)))
    hard('两侧 run.json 的 bars_sha256、config_sha256 相同',
         prun.get('bars_sha256') == rrun.get('bars_sha256') and prun.get('config_sha256') == rrun.get('config_sha256'),
         'bars_sha256 %s 与 %s；config_sha256 %s 与 %s' % (prun.get('bars_sha256'), rrun.get('bars_sha256'),
                                                          prun.get('config_sha256'), rrun.get('config_sha256')))
    hard('两侧 run.json 的 bars_sha256 等于清单指纹', prun.get('bars_sha256') == digest == rrun.get('bars_sha256'))
    hard('paper 成功行的 bars、signals、fills、final_equity、stop 等于摘要',
         pf.get('bars') == str(summary.get('bars_processed')) and pf.get('signals') == str(summary.get('signals_count'))
         and pf.get('fills') == str(summary.get('fills_count')) and pf.get('final_equity') == summary.get('final_equity')
         and pf.get('stop') == summary.get('stop_reason'),
         '成功行 %s' % {k: pf.get(k) for k in ('bars', 'signals', 'fills', 'final_equity', 'stop')})
    info('paper 的 run.json', 'run_mode=%s capture_status=%s stop_reason=%s' % (prun.get('run_mode'), prun.get('capture_status'), prun.get('stop_reason')))
    info('stream 块（frames_before_subscription、frames_other_stream、pongs）', json.dumps(prun.get('stream'), ensure_ascii=False))
    stream = prun.get('stream') or {}
    if stream.get('frames_before_subscription'):
        note('订阅确认之前的数据帧', '%s 个。实现只计数并丢弃，不归档，分不出内容；被丢的根在记录区间之外，数据集自首根起稠密。' % stream['frames_before_subscription'])

    # 八、实窗与结构对应。
    ledgers = {name: rows_of(paper / name) for name in LEDGERS}
    hard('四个账本的表头', all(ledgers[name][0] == LEDGER_HEADERS[name] for name in LEDGERS),
         '; '.join('%s：%r' % (name, ledgers[name][0]) for name in LEDGERS if ledgers[name][0] != LEDGER_HEADERS[name]))
    equity, sig, orders, fills = (ledgers[name][1] for name in ('equity.csv', 'signals.csv', 'orders.csv', 'fills.csv'))
    hard('equity.csv 恰 6 行', len(equity) == 6, len(equity))
    hard('equity 每行的 available_at_ms 等于 bars.csv 同开盘时刻那一行的值',
         all(avail.get(int(e['bar_open_time_ms'])) == int(e['available_at_ms']) for e in equity))
    hard('signals 每行的 available_at_ms 等于 bars.csv 同 id 那一行的值',
         all(avail.get(int(s['id'])) == int(s['available_at_ms']) for s in sig), checked=len(sig))
    if equity:
        hard('summary 的 bars_processed=6、last_bar_open_time_ms 等于末行开盘、final_equity 等于末行净值',
             summary.get('bars_processed') == 6 and summary.get('last_bar_open_time_ms') == opens[-1]
             and summary.get('final_equity') == equity[-1]['equity'],
             'bars_processed=%s last_bar_open_time_ms=%s final_equity=%s 与 %s' % (
                 summary.get('bars_processed'), summary.get('last_bar_open_time_ms'),
                 summary.get('final_equity'), equity[-1]['equity']))
    hard('summary 的 signals_count 等于 signals.csv 的行数', summary.get('signals_count') == len(sig),
         '%s 与 %d' % (summary.get('signals_count'), len(sig)))
    hard('六根成交量都大于 0', all(Decimal(r['volume']) > 0 for r in bars))
    accepted = {s['id']: s for s in sig if s['result'] == 'accepted'}
    hard('每张订单的 signal_id 是一条 accepted 信号', all(o['signal_id'] in accepted for o in orders), checked=len(orders))
    hard('accepted 信号数等于订单数', len(accepted) == len(orders), '%d 与 %d' % (len(accepted), len(orders)))
    hard('成交数等于 filled 订单数', len(fills) == sum(o['status'] == 'filled' for o in orders))
    hard('zero_volume_skips 全为 0', all(o['zero_volume_skips'] == '0' for o in orders), checked=len(orders))

    # 九、订单与成交的时序断言（与行情无关）。
    hard('signals 最多 5 行且每根至多一行', len(sig) <= 5 and len({s['id'] for s in sig}) == len(sig), len(sig))
    hard('信号的 id 是第 2 至 6 根的开盘，event_time_ms 等于 id 加 60000',
         all(s['id'].isdigit() and 2 <= index.get(int(s['id']), 0) <= 6 and int(s['event_time_ms']) == int(s['id']) + BAR_MS for s in sig),
         checked=len(sig))
    hard('订单的状态只有 filled、rejected、expired', set(o['status'] for o in orders) <= {'filled', 'rejected', 'expired'},
         sorted({o['status'] for o in orders}), checked=len(orders))
    hard('订单的 reason 只有空、insufficient_cash、expired_end',
         set(o['reason'] for o in orders) <= {'', 'insufficient_cash', 'expired_end'}, sorted({o['reason'] for o in orders}),
         checked=len(orders))
    cfg = prun.get('config', {})

    latency = int(cfg.get('latency_ms') or 0)

    def fill_bar(available):
        """开盘时刻减去 latency_ms 之后严格大于可用时刻的最早一根，没有就返回 None。与引擎第 3 步同一规则。"""
        return next((o for o in opens if o - latency > available), None)

    ok, detail = True, []
    for f in fills:
        s = accepted.get(f['signal_id'])
        modeled, recorded = int(f['modeled_fill_time_ms']), int(f['recorded_at_ms'])
        if s is None:
            ok = False
            detail.append('%s 找不到信号' % f['signal_id'])
            continue
        if modeled <= int(s['available_at_ms']) or modeled != fill_bar(int(s['available_at_ms'])):
            ok = False
            detail.append('%s 的成交 %d 不是开盘时刻严格大于信号可用时刻 %s 的最早一根' % (f['signal_id'], modeled, s['available_at_ms']))
        if avail.get(modeled) != recorded:
            ok = False
            detail.append('%s recorded_at_ms 不等于成交那一根的可用时刻' % f['signal_id'])
    hard('每笔成交：modeled_fill_time_ms 是「开盘时刻减去 latency_ms」严格大于信号 available_at_ms 的最早一根，'
         'recorded_at_ms 等于成交那一根的可用时刻', ok, '; '.join(detail), checked=len(fills))
    sides = [f['side'] for f in fills]
    hard('成交买卖交替，第一笔是买', sides == ['buy', 'sell'][:len(sides)], sides, checked=len(fills))
    hard('成交最多两笔', len(fills) <= 2, len(fills))
    modeled = [int(f['modeled_fill_time_ms']) for f in fills]
    fast = max(lat) < BAR_MS and latency == 0      # 接收延迟都小于 60 秒且没有延迟配置时，成交才落在信号收盘后的第二根开盘
    rejected = [o for o in orders if o['status'] == 'rejected']
    ok, detail = True, []
    for o in rejected:
        where = fill_bar(int(accepted[o['signal_id']]['available_at_ms']))
        if where is None:
            ok = False
            detail.append('%s 的订单没有可成交的一根，不该是拒单' % o['signal_id'])
            continue
        price, notional, fee, need = buy_cost(Decimal(by_open[where]['open']), Decimal(o['qty']), cfg)
        if o['side'] != 'buy':
            ok = False
            detail.append('%s 不是买单' % o['signal_id'])
        if o['reason'] != 'insufficient_cash':
            ok = False
            detail.append('%s 的 reason 是 %s' % (o['signal_id'], o['reason']))
        if not need > Decimal(cfg.get('initial_cash', '0')):
            ok = False
            detail.append('%s 所需现金 %s 不超过 %s' % (o['signal_id'], need, cfg.get('initial_cash')))
        detail.append('第 %d 根开盘 %s：买价 %s，名义额 %s，手续费 %s，所需 %s' % (index[where], by_open[where]['open'], price, notional, fee, need))
    hard('拒单只能是 buy，对应开盘价满足买入成本大于初始现金', ok, '; '.join(detail), checked=len(rejected))
    expired = [o for o in orders if o['reason'] == 'expired_end']
    if fast:
        if len(fills) == 2:
            hard('两笔成交是第 4 根开盘买、第 6 根开盘卖', modeled == [opens[3], opens[5]], modeled)
        elif len(fills) == 1:
            hard('一笔成交是买，落在第 4 至 6 根的开盘（信号在第 2 至 4 根收盘）', sides == ['buy'] and modeled[0] in opens[3:6], modeled)
        hard('expired_end 至多 1 张', len(expired) <= 1, len(expired))
        hard('expired_end 的信号在第 5 或 6 根收盘',
             all(index.get(int(accepted[o['signal_id']]['id']), 0) in (5, 6) for o in expired), checked=len(expired))
        early = [o for o in orders if index.get(int(o['signal_id']), 0) in (2, 3, 4)]
        hard('信号在第 2 至 4 根收盘的订单必是 filled 或 rejected',
             all(o['status'] in ('filled', 'rejected') for o in early), checked=len(early))
    else:
        why = []
        if max(lat) >= BAR_MS:
            why.append('最大接收延迟 %d 毫秒，达到 60 秒' % max(lat))
        if latency:
            why.append('配置的 latency_ms 为 %d' % latency)
        note('按位置写的断言', '；'.join(why) + '。「两笔是第 4、第 6 根」「一笔在第 4 至 6 根」「expired_end 的信号在第 5 或 6 根」'
             '这几条方案断言不适用，成交位置只按上面的通用规则核对。')
    hard('每张订单的状态与 reason 相称',
         all((o['status'], o['reason']) in (('filled', ''), ('rejected', 'insufficient_cash'), ('expired', 'expired_end')) for o in orders),
         checked=len(orders))

    # 十、金额重算：订单、成交、净值与摘要由 K 线、配置和 accepted 信号独立重算，再与 paper 的账本逐字段比较
    # （回放账本已由上面的 cmp 判定与 paper 逐字节相同）。
    try:
        want, bad = recalc_run(paper, bars, summary.get('status') == 'completed')
    except (OSError, ValueError, KeyError, TypeError, ArithmeticError) as e:
        return abort(d, '金额重算没法做：%r' % (e,))
    for name, key, cols in (('fills.csv', 'fills', FILL_COLS), ('orders.csv', 'orders', ORDER_COLS), ('equity.csv', 'equity', EQUITY_COLS)):
        empty = '这次运行没有%s，%s 零行与重算一致' % ('成交' if key == 'fills' else '订单', name) if not want[key] else ''
        hard('金额重算：%s 的 %s 逐字段相同' % (name, '、'.join(cols)), not bad[name], '；'.join(bad[name]) or empty,
             checked=len(want[key]))
    hard('金额重算：summary.json 的 %s 相同' % '、'.join(SUMMARY_COLS), not bad['summary'], '；'.join(bad['summary']))
    same = not any(bad.values())
    for key, what in COVERED:
        n = want['covered'][key]
        if n:
            hard('金额重算检验到：%s %d 个' % (key, n), same, '' if same else '账本与重算有不符，见上面几条')
        else:
            vacuous('金额重算检验到：%s' % key, '这次运行没有这类实例（%s），对应的算式没有检验到' % what)
    info('重算的期末现金、持仓、净值、手续费合计', 'cash=%s position=%s equity=%s fees=%s' % (
        want['summary']['final_cash'], want['summary']['final_position'], want['summary']['final_equity'], want['summary']['total_fees']))

    # 十一、报告的订单表：paper 与 replay-1 两份各自对自己的账本（两者已由 cmp 判定逐字节相同）。
    base, unit = manifest.get('base_unit'), manifest.get('quote_unit')
    for label in ('paper', 'replay-1'):
        name = '%s 报告的订单表' % label
        try:
            kind, content = order_section(d / label / 'report.html')
        except (OSError, ValueError) as e:
            hard(name, False, 'report.html 读不出来：%s' % e)
            continue
        if kind == 'note':
            if not orders and content == ORDERS_NOTE:
                vacuous(name, 'orders.csv 零行，报告「订单」标题下是固定的一句「%s」' % ORDERS_NOTE)
            else:
                hard(name, False, '账本是 %d 张订单，报告「订单」标题下没有表格，只有 %r' % (len(orders), content))
        elif kind == 'none':
            hard(name, False, content)
        elif not orders:
            hard(name, False, 'orders.csv 零行，报告里却有 %d 行的订单表' % len(content['rows']))
        else:
            problems = report_problems(content, orders, fills, base, unit)
            hard(name + '：与 orders.csv、fills.csv 逐格相同（两个时刻格按毫秒比较）', not problems, '；'.join(problems),
                 checked=len(orders))

    # 十二、订单结果的类别；零成交时说明来源。
    if fills:
        category = '成交'
    elif not sig:
        category = '零成交：没有上涨收盘，零信号'
    elif rejected and expired:
        category = '零成交：现金不足（拒单 %d 张，另有到期 %d 张）' % (len(rejected), len(expired))
    elif rejected:
        category = '零成交：现金不足，全部拒单'
    elif expired:
        category = '零成交：首个上涨收盘在第 %s 根，一张到期' % '、'.join(str(index[int(accepted[o['signal_id']]['id'])]) for o in expired)
    else:
        category = '不属于列出的四类'
    hard('订单结果属于四类之一', category != '不属于列出的四类')
    info('订单结果的类别', category + ('' if fills else '；线上没有检验到成交路径'))
    for name in LEDGERS:
        info(name, '\n'.join(','.join(r.values()) for r in {'signals.csv': sig, 'orders.csv': orders, 'fills.csv': fills, 'equity.csv': equity}[name]) or '（没有数据行）')
    info('paper 目录的文件', ', '.join(sorted(str(p.relative_to(paper)) for p in paper.rglob('*') if p.is_file())))
    state['complete'] = True
    return finish(d)


def finish(d=None):
    judged = [r for r in results if r['kind'] in ('硬判据', '空过')]
    failed = [r for r in judged if not r['ok']]
    empty = [r for r in results if r['kind'] == '空过']
    width = max([len(r['name']) for r in results] + [0])
    lines = []
    for r in results:
        mark = {'硬判据': '通过' if r['ok'] else '失败', '空过': '空过', '标注': '标注', '记录': '记录'}[r['kind']]
        lines.append('[%s] %-*s %s' % (mark, width, r['name'], r['detail']))
    lines.append('硬判据 %d 条（其中空过 %d 条），失败 %d 条；%s' % (len(judged), len(empty), len(failed),
                                                        '全部条目跑完' if state['complete'] else '没有跑完全部条目'))
    verdict = '通过' if state['complete'] and not failed else '不通过'
    lines.insert(0, '核对结论：%s（%s）' % (verdict, d))
    (d / 'check.txt').write_text('\n'.join(lines) + '\n', encoding='utf-8')
    (d / 'check.json').write_text(json.dumps({'verdict': verdict, 'results': results}, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    sys.stdout.write('\n'.join(lines) + '\n')
    return 0 if verdict == '通过' else 1


if __name__ == '__main__':
    sys.exit(main())
