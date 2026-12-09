#!/usr/bin/env python3
"""check.py 的离线自测（S7 修订）。

用法：python3 -B selftest.py
结果写在脚本旁边的 selftest/summary.txt，退出码 0 表示全部符合预期。入库的副本不要在原地运行：tools/ 在冻结
范围之内，自测又要往脚本旁边写 selftest/。先把 tools/acceptance/*.py 复制到证据目录，从那里运行。

两层：
一、端到端。用合成行情造出几种订单结果的证据目录，逐个跑 check.py：正例应「通过」，指定的判据要么记成
   「空过」、要么写明检验到；另造一批被改坏的证据，确认 check.py 判「不通过」，并且是指定的判据拦住的。
   每个目录的账本由 bin/quay 回放合成录制目录得到（引擎输出是真的），录制文件、stdout、stderr、起止时刻
   是按实现拼出来的。
二、重算函数。直接调用 check.py 的 recalc_run，对第一层的十种行情和四种专门造的样本（零量跳过、below_min_order、
   price_zero、notional_zero）核对账本，不符应为 0；改坏账本后应报出不符。后四类不在六根线上录制那些判据的
   范围里（例如「六根成交量都大于 0」「zero_volume_skips 全为 0」），只能在这一层核对。这四份由脚本自己手写
   time_mode=historical-close 的数据集和外部信号文件，再用 bin/quay 跑出账本：外部信号只能配这种数据集，
   而内置策略的配置校验不允许目标仓位小于最小下单量，below_min_order 这一类只能靠外部信号造。

合成录制里的 run.json 借回放的结果改写成 paper 写出的样子：run_mode 改成 live，config_sha256 用规范化配置的
指纹（紧凑 JSON 的 sha256）。黄金配置的这个指纹写成常量 REF_SHA，取自 11-30 的真实样本（S6 时对照过）；
脚本不读 out/ 下不入库的文件，换一台机器也能跑。
"""
import csv
import hashlib
import json
import re
import shutil
import subprocess
import sys
from datetime import datetime, timedelta, timezone
from decimal import Decimal
from pathlib import Path

HERE = Path(__file__).resolve().parent


def project_root():
    """从脚本所在位置向上找含 go.mod 的目录。入库的副本在 tools/acceptance/，运行时用的是证据目录里的副本。"""
    for p in HERE.parents:
        if (p / 'go.mod').is_file():
            return p
    sys.exit('找不到项目根目录（向上没有 go.mod）')


ROOT = project_root()
sys.path.insert(0, str(HERE))
import check as checkmod  # noqa: E402  只用它的 recalc_run（金额重算）；判据仍由子进程跑 check.py 来核对

BIN = ROOT / 'bin' / 'quay'
CONFIG = ROOT / 'testdata' / 'golden' / 'sma-settings.json'
REF_SHA = 'e91018828273b42e58bbf9d69df7cf0a860985db73cc88d237d986f797f36c53'   # 黄金配置规范化后的指纹
MARK = '.quay-selftest'
BASE = 1796022540000
MINUTE = 60000
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)
IDENTITY = {'schema_version': 1, 'source': 'okx-paper', 'market': 'SPOT', 'instrument': 'BTC-USDT',
            'base_unit': 'BTC', 'quote_unit': 'USDT', 'bar_ms': 60000,
            'time_mode': 'recorded-receive', 'gap_policy': 'dense'}
SUBSCRIBED = 'quay paper: 已订阅 candle1m BTC-USDT，等待第一根收盘 K 线'
ORDERS_NOTE = checkmod.ORDERS_NOTE
FAKE_TABLE = ('<table id="orders"><caption>订单（1 行）</caption><thead><tr><th scope="col">来源</th></tr></thead>'
              '<tbody><tr><td>x</td></tr></tbody></table>')
CASES = [
    # 名称，六根收盘价，六根的接收延迟（毫秒，负数表示本机时钟落后），预期的类别关键字；
    # 可选的第 5 项：latency 是配置里的 latency_ms；vacuous 是必须记成「空过」的判据名关键字，exercised 是必须
    # 以硬判据通过并写明检验到的判据名关键字。
    ('one-fill', ['100', '101', '100', '101', '100', '101'], [475, 577, 653, 500, 800, 650], '成交',
     {'exercised': ['买入成交 1 个']}),
    ('one-fill-late3', ['100', '99', '101', '102', '99', '98'], [500] * 6, '成交',      # 第 3 根收盘出信号，第 5 根开盘成交
     {'exercised': ['买入成交 1 个']}),
    ('one-fill-late4', ['100', '99', '98', '101', '100', '99'], [500] * 6, '成交',      # 第 4 根收盘出信号，第 6 根开盘成交
     {'exercised': ['买入成交 1 个']}),
    ('two-fills', ['100', '101', '100', '99', '100', '101'], [500] * 6, '成交',
     {'exercised': ['买入成交 1 个', '卖出成交 1 个', '期末未成交 1 个', 'paper 报告的订单表', 'replay-1 报告的订单表']}),
    ('latency-70s', ['100', '101', '100', '99', '100', '101'], [500] * 6, '成交',       # 配置 latency_ms=70000：成交顺延到第 5 根开盘
     {'latency': 70000, 'exercised': ['买入成交 1 个']}),
    ('slow-link', ['100', '101', '100', '101', '100', '101'], [500, 90000, 500, 500, 500, 500], '成交',   # 第 2 根收盘后 90 秒才收到，成交顺延到第 5 根开盘
     {'exercised': ['买入成交 1 个']}),
    ('zero-signal', ['100', '99', '98', '97', '96', '95'], [500] * 6, '零信号',
     {'vacuous': ['金额重算：fills.csv', '金额重算：orders.csv', '金额重算检验到：买入成交', 'paper 报告的订单表',
                  'replay-1 报告的订单表']}),
    ('expired-only', ['100', '99', '98', '97', '99', '98'], [500] * 6, '一张到期',
     {'exercised': ['期末未成交 1 个']}),
    ('rejected', ['100000', '100010', '100005', '100020', '100010', '100030'], [500] * 6, '现金不足',
     {'exercised': ['拒单 insufficient_cash 2 个']}),          # 两次买入都因现金不足被拒，最后一张到期
    ('clock-behind', ['100', '101', '100', '101', '100', '101'], [-120, 50, 600, 300, 450, 200], '成交',
     {'exercised': ['买入成交 1 个']}),
]


def bar(price, volume='1.00000000'):
    """第二层样本里的一根 K 线：开盘、收盘相同，给开盘价与成交量。"""
    return (price, price, volume)


def targets(qty, sell_minute):
    """第二层样本的两条外部信号：(信号 id, 可用时刻是从第 0 根开盘起第几分钟的收盘, 目标仓位)。
    买入在第 2 分钟收盘后可用，开盘严格晚于它的第 4 根（下标 3）上成交；卖出在 sell_minute 收盘后可用。"""
    return [('buy-1', 2, qty), ('sell-1', sell_minute, '0.00000000')]


FLAT100 = [bar('100.00000000')] * 7
# 第二层的四种样本：名称，各根 K 线，对黄金配置的改动（去掉策略、改成 signals 模式之后），外部信号，
# 重算里必须检验到的类别及个数。
SPECIALS = [
    # 第 4 根成交量为零，买入顺延到第 5 根（下标 4）开盘并计一次零量跳过；卖出在第 5 分钟收盘后可用，第 7 根开盘成交。
    ('zero-skip', FLAT100[:3] + [bar('100.00000000', '0.00000000')] + FLAT100[4:],
     {'max_position_base': '1.00000000'}, targets('1.00000000', 5),
     {'零量跳过': 1, '买入成交': 1, '卖出成交': 1}),
    # 最小下单量 2，大于目标 1：买入被整单拒绝；随后的卖出目标 0 等于仓位，记 unchanged、不产生订单。
    ('below-min', FLAT100[:6], {'max_position_base': '3.00000000', 'min_order_base': '2.00000000'},
     targets('1.00000000', 4), {'拒单 below_min_order': 1}),
    # 价格步进 100：买价 100.05 向上取到 200，卖价 99.95 向下取到 0，卖出因成交价为 0 被拒。
    ('price-zero', FLAT100[:6], {'max_position_base': '1.00000000', 'price_step_quote': '100.00000000'},
     targets('1.00000000', 4), {'拒单 price_zero': 1, '买入成交': 1}),
    # 数量 1e-8、价格 0.011：买价 0.02，卖出价 0.01，卖出名义额 1e-10 向下取整是 0。
    ('notional-zero', [bar('0.01100000')] * 6, {'max_position_base': '0.00000001'},
     targets('0.00000001', 4), {'拒单 notional_zero': 1, '买入成交': 1}),
]


def guard(out):
    """自测只往脚本旁边的 selftest/ 写东西。仓库根和冻结范围（tools/、cmd/、internal/、testdata/）里不放；
    已有的 selftest/ 只在带着本脚本写的标记时才清掉。"""
    inside = [n for n in ('tools', 'cmd', 'internal', 'testdata') if HERE == ROOT / n or ROOT / n in HERE.parents]
    if HERE == ROOT or inside:
        sys.exit('不要在这里运行自测：它要往脚本旁边写 selftest/，而这里是仓库根或冻结范围（%s）。\n'
                 '先把 tools/acceptance/*.py 复制到证据目录，从那里运行。' % ('、'.join(inside) or '仓库根'))
    if out.exists():
        if not (out / MARK).is_file():
            sys.exit('%s 已存在，又不是自测留下的（没有 %s），不覆盖' % (out, MARK))
        shutil.rmtree(out)
    out.mkdir(parents=True)
    (out / MARK).write_text('quay 自测的输出目录，可以整目录删除\n', encoding='utf-8')


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def utc_text(ms):
    """与报告 utcSecond 同一写法：整秒不带毫秒，否则三位毫秒。"""
    return (EPOCH + timedelta(milliseconds=ms)).strftime('%Y-%m-%dT%H:%M:%S') + ('.%03dZ' % (ms % 1000) if ms % 1000 else 'Z')


def progress(n, row, total):
    delay = row['received'] - row['close']
    if delay < 0:
        return 'quay paper: 已录制第 %d/%d 根 K 线（开盘 %s），收盘前 %d 毫秒收到（本机时钟可能比 OKX 慢）' % (
            n, total, row['utc'], -delay)
    return 'quay paper: 已录制第 %d/%d 根 K 线（开盘 %s），收盘后 %d 毫秒收到' % (n, total, row['utc'], delay)


def replay(evidence, argv):
    """用 bin/quay 回放，账本写到 evidence/paper。"""
    paper = evidence / 'paper'
    p = subprocess.run([str(BIN), 'backtest'] + argv + ['--out', str(paper)], capture_output=True, text=True, cwd=ROOT)
    if p.returncode != 0:
        sys.exit('合成数据回放失败：退出 %d %s %s' % (p.returncode, p.stdout, p.stderr))
    return paper


def build(evidence, closes, delays, latency=0):
    """拼出合成录制目录（线上录制留下的那一套文件），回放一次得到账本，再拼出 paper 目录与起止文件。
    latency 是配置里的 latency_ms。"""
    cap = evidence / 'capture'
    (cap / 'raw').mkdir(parents=True)
    rows, prev_available = [], 0
    for i, close in enumerate(closes):
        opened = BASE + i * MINUTE
        price = closes[i - 1] if i else close
        high, low = str(max(float(price), float(close))), str(min(float(price), float(close)))
        high, low = ('%.8f' % float(high)), ('%.8f' % float(low))
        row = {'open': opened, 'close': opened + 60000, 'open_price': price, 'high': high, 'low': low,
               'close_price': close, 'volume': '1.23456789'}
        row['received'] = row['close'] + delays[i]
        row['available'] = max(row['received'], row['close'], prev_available)
        prev_available = row['available']
        row['utc'] = (EPOCH + timedelta(milliseconds=opened)).strftime('%Y-%m-%dT%H:%M:%SZ')
        rows.append(row)
    lines = ['open_time_ms,close_time_ms,available_at_ms,received_at_ms,open,high,low,close,volume']
    for r in rows:
        lines.append('%d,%d,%d,%d,%s,%s,%s,%s,%s' % (
            r['open'], r['close'], r['available'], r['received'], r['open_price'], r['high'], r['low'], r['close_price'], r['volume']))
    raw_csv = ('\n'.join(lines) + '\n').encode()
    (cap / 'bars.csv').write_bytes(raw_csv)
    (cap / 'start.json').write_text(json.dumps(IDENTITY, indent=2) + '\n')
    for n, r in enumerate(rows, 1):
        okx = lambda x: ('%f' % float(x)).rstrip('0').rstrip('.')          # OKX 的价格不带尾零
        body = {'arg': {'channel': 'candle1m', 'instId': 'BTC-USDT'},
                'data': [[str(r['open']), okx(r['open_price']), okx(r['high']), okx(r['low']), okx(r['close_price']), r['volume'], '1', '1', '1']]}
        (cap / 'raw' / ('%06d.json' % n)).write_text(json.dumps({'received_at_ms': r['received'], 'body': json.dumps(body, separators=(',', ':'))}, indent=2) + '\n')
    manifest = dict(IDENTITY, from_ms=rows[0]['open'], to_ms=rows[-1]['close'], row_count=len(rows),
                    missing_count=0, duplicates_ignored=0, unconfirmed_skipped=0,
                    bars_sha256=hashlib.sha256(raw_csv).hexdigest(),
                    capture_status='completed', stop_reason='max_bars_reached')
    (cap / 'dataset.json').write_text(json.dumps(manifest, indent=2) + '\n')
    overrides = {'latency_ms': latency} if latency else {}
    config_path = CONFIG
    if overrides:
        settings = json.loads(CONFIG.read_text(encoding='utf-8'))
        settings.update(overrides)
        config_path = evidence / 'settings.json'
        config_path.write_text(json.dumps(settings, ensure_ascii=False, indent=2) + '\n')
    paper = replay(evidence, ['--config', str(config_path), '--capture', str(cap)])
    shutil.copytree(cap, paper / 'capture')
    # 回放不显式给 --config 时读父目录 run.json：要求 run_mode 是 live，并核对 config_sha256 等于
    # 规范化配置的指纹（紧凑 JSON 的 sha256）。这里的账本来自 backtest，所以把这两处改成 paper 写出的样子；
    # 摘要的 stop_reason 同理改成 max_bars_reached。不改配置时，规范化指纹应等于留档的黄金配置指纹。
    run = json.loads((paper / 'run.json').read_text(encoding='utf-8'))
    canonical = hashlib.sha256(json.dumps(run['config'], ensure_ascii=False, separators=(',', ':')).encode()).hexdigest()
    if not overrides and canonical != REF_SHA:
        sys.exit('黄金配置规范化后的指纹与留档值对不上：%s' % canonical)
    run['run_mode'], run['config_sha256'] = 'live', canonical
    (paper / 'run.json').write_text(json.dumps(run, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    summary = json.loads((paper / 'summary.json').read_text(encoding='utf-8'))
    summary['stop_reason'] = 'max_bars_reached'
    (paper / 'summary.json').write_text(json.dumps(summary, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    (evidence / 'paper.stdout').write_text(
        'ok out=%s mode=paper bars=%d signals=%d fills=%d final_equity=%s stop=%s duplicates_ignored=0 unconfirmed_skipped=0\n' % (
            paper, summary['bars_processed'], summary['signals_count'], summary['fills_count'],
            summary['final_equity'], summary['stop_reason']))
    (evidence / 'paper.stderr').write_text('\n'.join([SUBSCRIBED] + [progress(n, r, len(rows)) for n, r in enumerate(rows, 1)]) + '\n')
    (evidence / 'exitcode').write_text('0\n')
    start, end = (rows[0]['open'] - 45000) / 1000, (rows[-1]['received'] + 1000) / 1000
    (evidence / 'start.wall').write_text('%.9f\n' % start)
    (evidence / 'end.wall').write_text('%.9f\n' % end)
    (evidence / 'start.uptime').write_text('1000.00\n')
    (evidence / 'end.uptime').write_text('%.2f\n' % (1000 + end - start))
    (evidence / 'command.txt').write_text('合成证据，没有真实命令\n')
    (evidence / 'launch.json').write_text(json.dumps({'mode': 'offline-selftest'}, ensure_ascii=False) + '\n')


def build_raw(evidence, bars, config, signals):
    """第二层样本用：手写一个 time_mode=historical-close 的数据集（data/）和外部信号文件，用 bin/quay 跑出账本
    （paper/）。bars 每根是 build 里 bar() 那样的三元组；配置取黄金配置去掉策略、改成 signals 模式，再改 config。"""
    data = evidence / 'data'
    data.mkdir(parents=True)
    lines = [','.join(checkmod.BARS_HEADER)]
    for i, (open_, close, volume) in enumerate(bars):
        opened = BASE + i * MINUTE
        high, low = '%f' % max(Decimal(open_), Decimal(close)), '%f' % min(Decimal(open_), Decimal(close))
        lines.append('%d,%d,%d,,%s,%s,%s,%s,%s' % (opened, opened + MINUTE, opened + MINUTE, open_, high, low, close, volume))
    raw_csv = ('\n'.join(lines) + '\n').encode()
    (data / 'bars.csv').write_bytes(raw_csv)
    meta = {'schema_version': 1, 'source': 'fixture', 'market': 'fixture-spot', 'instrument': 'BTC-USDT',
            'base_unit': 'BTC', 'quote_unit': 'USDT', 'bar_ms': 60000, 'from_ms': BASE, 'to_ms': BASE + len(bars) * MINUTE,
            'row_count': len(bars), 'time_mode': 'historical-close', 'gap_policy': 'dense', 'missing_count': 0,
            'duplicates_ignored': 0, 'unconfirmed_skipped': 0, 'bars_sha256': hashlib.sha256(raw_csv).hexdigest()}
    (data / 'dataset.json').write_text(json.dumps(meta, indent=2) + '\n')
    lines = ['source,id,market,instrument,event_time_ms,available_at_ms,target_base']
    for sid, minute, target in signals:
        moment = BASE + minute * MINUTE
        lines.append('selftest,%s,fixture-spot,BTC-USDT,%d,%d,%s' % (sid, moment, moment, target))
    (evidence / 'signals-in.csv').write_text('\n'.join(lines) + '\n', encoding='utf-8')
    settings = {k: v for k, v in json.loads(CONFIG.read_text(encoding='utf-8')).items() if k != 'strategy'}
    settings['mode'] = 'signals'
    settings.update(config)
    config_path = evidence / 'settings.json'
    config_path.write_text(json.dumps(settings, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    replay(evidence, ['--dataset', str(data), '--signals', str(evidence / 'signals-in.csv'), '--config', str(config_path)])


def check(evidence):
    p = subprocess.run([sys.executable, '-B', str(HERE / 'check.py'), str(evidence)], capture_output=True, text=True, cwd=ROOT)
    return p.returncode, p.stdout + p.stderr


def recalc_of(evidence, bars_path):
    """用 check.py 的重算函数核对一份证据目录的 paper 账本（正常结束的运行）。返回 (want, bad)。"""
    return checkmod.recalc_run(evidence / 'paper', checkmod.rows_of(bars_path)[1], True)


def results_of(evidence):
    path = evidence / 'check.json'
    return json.loads(path.read_text(encoding='utf-8'))['results'] if path.exists() else []


BASE_CLOSES, BASE_DELAYS = ['100', '101', '100', '99', '100', '101'], [500] * 6   # 第 4 根开盘买、第 6 根开盘卖，另有 1 张到期


def rewrite(path, old, new, count=1):
    """改坏一个文本文件；old 必须恰好出现 count 次，免得改了个寂寞。"""
    text = path.read_text(encoding='utf-8')
    assert text.count(old) >= count, (path.name, old)
    path.write_text(text.replace(old, new, count), encoding='utf-8')


def write_csv(path, rows):
    with path.open('w', newline='', encoding='utf-8') as f:
        csv.writer(f, lineterminator='\n').writerows(rows)


def edit_csv(path, row, column, value):
    """改账本里的一个格：第 row 行数据（从 0 数）、名为 column 的列。"""
    with path.open(newline='', encoding='utf-8') as f:
        rows = list(csv.reader(f))
    assert 0 <= row < len(rows) - 1, (path, row)
    rows[row + 1][rows[0].index(column)] = value
    write_csv(path, rows)


def edit_json(path, key, value):
    """改 JSON 文件里的一个顶层字段，写回时保持两格缩进。"""
    doc = json.loads(path.read_text(encoding='utf-8'))
    doc[key] = value
    path.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')


def drop_last_row(path):
    with path.open(newline='', encoding='utf-8') as f:
        rows = list(csv.reader(f))
    assert len(rows) >= 3, path
    write_csv(path, rows[:-1])


def ledger_copies(evidence, name):
    return [evidence / d / name for d in ('paper', 'replay-1', 'replay-2')]


def ledger_edit(evidence, name, row, column, value):
    """paper 与两个回放目录里的同一份账本改同一个格：cmp 与 diff 都看不出，只有按规则重算的判据能拦。"""
    for f in ledger_copies(evidence, name):
        edit_csv(f, row, column, value)


def order_table(path):
    """报告里订单表的整段 HTML（<table id="orders">…</table>）：返回 (整篇, 匹配)。"""
    html = path.read_text(encoding='utf-8')
    m = re.search(r'<table id="orders">.*?</table>', html, re.S)
    assert m, '报告里没有订单表：%s' % path
    return html, m


def put_table(path, html, m, segment):
    path.write_text(html[:m.start()] + segment + html[m.end():], encoding='utf-8')


def in_order_table(path, old, new):
    """只改订单表那一段里的第一处文字。"""
    html, m = order_table(path)
    assert old in m.group(0), (path, old)
    put_table(path, html, m, m.group(0).replace(old, new, 1))


def replace_table(path, replacement):
    html, m = order_table(path)
    put_table(path, html, m, replacement)


def report_drop_row(path):
    """删掉订单表的最后一个 <tr>。"""
    html, m = order_table(path)
    segment = m.group(0)
    last = list(re.finditer(r'<tr>.*?</tr>', segment, re.S))[-1]
    put_table(path, html, m, segment[:last.start()] + segment[last.end():])


def report_caption(path):
    """把订单表标题里的行数加 1。"""
    html, m = order_table(path)
    new, n = re.subn(r'<caption>订单（(\d+) 行）</caption>',
                     lambda mm: '<caption>订单（%d 行）</caption>' % (int(mm.group(1)) + 1), m.group(0), count=1)
    assert n == 1, path
    put_table(path, html, m, new)


def report_edit(evidence, label, column):
    """改订单表里的一个成交格：按账本里的值找到那一格，数值换成末位加 1，时刻换成晚 1 秒。"""
    path = evidence / label / 'report.html'
    raw = checkmod.rows_of(evidence / label / 'fills.csv')[1][0][column]
    moment = column in ('modeled_fill_time_ms', 'recorded_at_ms')
    old = utc_text(int(raw)) if moment else raw
    new = utc_text(int(raw) + 1000) if moment else raw[:-1] + str((int(raw[-1]) + 1) % 10)
    html, m = order_table(path)
    assert ('>%s<' % old) in m.group(0), (path, old)
    put_table(path, html, m, m.group(0).replace('>%s<' % old, '>%s<' % new, 1))


# 名称，是否先让脚本生成回放目录，改坏的动作，必须出现在失败条目里的关键字；可选的第 5 项是以哪个正例为底（默认是 BASE）。
TAMPERS = [
    ('tamper-fill', False,
     lambda e: rewrite(e / 'paper' / 'fills.csv', '998.99', '999.99'),
     ['cmp paper/fills.csv 与 replay-1/fills.csv']),
    ('tamper-latency', False,
     lambda e: rewrite(e / 'paper' / 'capture' / 'bars.csv', '1796022660500', '1796022780500'),
     ['清单指纹等于 bars.csv 的 sha256', 'available_at_ms 等于接收']),
    ('tamper-progress', False,
     lambda e: rewrite(e / 'paper.stderr', '收盘后 500 毫秒', '收盘后 501 毫秒'),
     ['进度行与 bars.csv 逐行对应']),
    ('tamper-failure-json', False,
     lambda e: (e / 'paper' / 'failure.json').write_text('{}\n'),
     ['paper 目录里没有 failure.json']),
    ('tamper-exitcode', False,
     lambda e: (e / 'exitcode').write_text('3\n'),
     ['录制进程退出码为 0']),
    ('tamper-stderr-extra', False,
     lambda e: (e / 'paper.stderr').write_text((e / 'paper.stderr').read_text(encoding='utf-8') + 'quay paper: 多出来的一行\n'),
     ['stderr 只有进度行与已订阅行']),
    ('tamper-stderr-nosub', False,
     lambda e: (e / 'paper.stderr').write_text(''.join((e / 'paper.stderr').read_text(encoding='utf-8').splitlines(True)[1:])),
     ['已订阅行至少一行']),
    ('tamper-stderr-direction', False,
     lambda e: rewrite(e / 'paper.stderr', '收盘后 500 毫秒', '收盘前 500 毫秒'),
     ['进度行与 bars.csv 逐行对应']),
    ('tamper-raw-names', False,
     lambda e: (e / 'paper' / 'capture' / 'raw' / '000006.json').rename(e / 'paper' / 'capture' / 'raw' / '000007.json'),
     ['raw/ 文件名从 000001.json 起连续']),
    ('tamper-success-line', False,
     lambda e: (e / 'paper.stdout').write_text(re.sub(r'final_equity=(\d+\.\d{7})(\d)',
                                                     lambda m: 'final_equity=%s%d' % (m.group(1), (int(m.group(2)) + 1) % 10),
                                                     (e / 'paper.stdout').read_text(encoding='utf-8'))),
     ['paper 成功行的 bars、signals、fills、final_equity、stop 等于摘要']),
    ('tamper-three-fills', False,
     lambda e: (e / 'paper' / 'fills.csv').write_text(
         (e / 'paper' / 'fills.csv').read_text(encoding='utf-8') + (e / 'paper' / 'fills.csv').read_text(encoding='utf-8').splitlines(True)[1]),
     ['cmp paper/fills.csv 与 replay-1/fills.csv', '成交数等于 filled 订单数']),
    ('tamper-order-cancelled', False,
     lambda e: rewrite(e / 'paper' / 'orders.csv', ',filled,,0', ',cancelled,session_interrupted,0'),
     ['订单的状态只有 filled、rejected、expired', 'cmp paper/orders.csv 与 replay-1/orders.csv']),
    # 下面几项要先让脚本生成回放目录，再把 paper 与两个回放目录一起改坏，才轮得到专门的判据来拦
    ('tamper-replay-config-sha', True,
     lambda e: rewrite(e / 'replay-1' / 'run.json', '"config_sha256": "' + REF_SHA, '"config_sha256": "' + '0' * 64),
     ['两侧 run.json 的 bars_sha256、config_sha256 相同']),
    ('tamper-replay-no-runjson', True,
     lambda e: (e / 'replay-1' / 'run.json').unlink(),
     ['核对跑完了全部条目']),
    ('tamper-fill-direction', True,
     lambda e: [rewrite(f, ',buy,0.01000000,', ',sell,0.01000000,') for f in ledger_copies(e, 'fills.csv')],
     ['成交买卖交替，第一笔是买']),
    ('tamper-fill-time', True,
     lambda e: [rewrite(f, ',1796022720000,', ',1796022660000,') for f in ledger_copies(e, 'fills.csv')],
     ['最早一根']),
    ('tamper-missing-start', False,
     lambda e: (e / 'start.wall').unlink(),
     ['核对跑完了全部条目']),
    ('tamper-zero-rows', False,
     lambda e: (e / 'paper' / 'capture' / 'bars.csv').write_text(
         (e / 'paper' / 'capture' / 'bars.csv').read_text(encoding='utf-8').splitlines(True)[0]),
     ['核对跑完了全部条目']),
    # 下面几项把 paper 与两个回放目录里的同一份账本改成一样：cmp 与 diff 都看不出，只有金额重算能拦。
    # 重算只看 K 线、配置和 accepted 信号，所以改哪份账本就只有那一份报不符。
    ('tamper-fee-consistent', True,
     lambda e: ledger_edit(e, 'fills.csv', 0, 'fee', '0.99999999'),
     ['金额重算：fills.csv']),
    ('tamper-total-fees-consistent', True,
     lambda e: [edit_json(f, 'total_fees', '0.99999999') for f in ledger_copies(e, 'summary.json')],
     ['金额重算：summary.json']),
    ('tamper-drawdown-consistent', True,
     lambda e: ledger_edit(e, 'equity.csv', 3, 'drawdown', '0.12345678'),
     ['金额重算：equity.csv']),
    ('tamper-skips-consistent', True,
     lambda e: ledger_edit(e, 'orders.csv', 0, 'zero_volume_skips', '1'),
     ['金额重算：orders.csv', 'zero_volume_skips 全为 0']),
    ('tamper-order-qty-consistent', True,
     lambda e: ledger_edit(e, 'orders.csv', 0, 'qty', '0.01000002'),
     ['金额重算：orders.csv']),
    ('tamper-signal-target-consistent', True,
     lambda e: ledger_edit(e, 'signals.csv', 0, 'target_base', '0.00900000'),
     ['金额重算：orders.csv']),
    # 报告的订单表：账本不动，只改 report.html
    ('tamper-report-fee', True,
     lambda e: report_edit(e, 'paper', 'fee'),
     ['paper 报告的订单表']),
    ('tamper-replay-report-fee', True,
     lambda e: report_edit(e, 'replay-1', 'notional'),
     ['replay-1 报告的订单表']),
    ('tamper-report-fill-time', True,
     lambda e: report_edit(e, 'paper', 'modeled_fill_time_ms'),
     ['paper 报告的订单表']),
    ('tamper-report-recorded-time', True,
     lambda e: report_edit(e, 'paper', 'recorded_at_ms'),
     ['paper 报告的订单表']),
    ('tamper-report-row-drop', True,
     lambda e: report_drop_row(e / 'paper' / 'report.html'),
     ['paper 报告的订单表']),
    ('tamper-report-status-word', True,
     lambda e: in_order_table(e / 'paper' / 'report.html', '已成交（filled）', '已过期（expired）'),
     ['paper 报告的订单表']),
    ('tamper-report-caption', True,
     lambda e: report_caption(e / 'paper' / 'report.html'),
     ['paper 报告的订单表']),
    ('tamper-report-table-for-note', True,
     lambda e: replace_table(e / 'paper' / 'report.html', '<p class="muted">%s</p>' % ORDERS_NOTE),
     ['paper 报告的订单表']),
    # 没有订单的正例：只有那一句固定的提示才算空过
    ('tamper-report-note-wording', False,
     lambda e: rewrite(e / 'paper' / 'report.html', ORDERS_NOTE, '本次运行没有信号。'),
     ['paper 报告的订单表'], 'zero-signal'),
    ('tamper-report-note-gone', False,
     lambda e: rewrite(e / 'paper' / 'report.html', '<p class="muted">%s</p>' % ORDERS_NOTE, ''),
     ['paper 报告的订单表'], 'zero-signal'),
    ('tamper-report-fake-table', False,
     lambda e: rewrite(e / 'paper' / 'report.html', '<p class="muted">%s</p>' % ORDERS_NOTE,
                       FAKE_TABLE + '<p class="muted">%s</p>' % ORDERS_NOTE),
     ['paper 报告的订单表'], 'zero-signal'),
]

# 第二层的改坏样本：名称，以哪份样本为底（'two-fills' 是 BASE 行情），改坏的动作，必须报出不符的账本
RECALC_TAMPERS = [
    ('recalc-skip-count', 'zero-skip',
     lambda e: edit_csv(e / 'paper' / 'orders.csv', 0, 'zero_volume_skips', '0'), ['orders.csv']),
    ('recalc-skip-fill-time', 'zero-skip',
     lambda e: edit_csv(e / 'paper' / 'fills.csv', 0, 'modeled_fill_time_ms', str(BASE + 3 * MINUTE)), ['fills.csv']),
    ('recalc-below-min-reason', 'below-min',
     lambda e: edit_csv(e / 'paper' / 'orders.csv', 0, 'reason', 'price_zero'), ['orders.csv']),
    ('recalc-price-zero-status', 'price-zero',
     lambda e: edit_csv(e / 'paper' / 'orders.csv', 1, 'status', 'filled'), ['orders.csv']),
    ('recalc-notional-zero-reason', 'notional-zero',
     lambda e: edit_csv(e / 'paper' / 'orders.csv', 1, 'reason', 'price_zero'), ['orders.csv']),
    ('recalc-fill-fee', 'two-fills',
     lambda e: edit_csv(e / 'paper' / 'fills.csv', 0, 'fee', '0.99999999'), ['fills.csv']),
    ('recalc-total-fees', 'two-fills',
     lambda e: edit_json(e / 'paper' / 'summary.json', 'total_fees', '0.99999999'), ['summary']),
    ('recalc-max-drawdown', 'two-fills',
     lambda e: edit_json(e / 'paper' / 'summary.json', 'max_drawdown_ratio', '0.99999999'), ['summary']),
    ('recalc-final-equity', 'two-fills',
     lambda e: edit_json(e / 'paper' / 'summary.json', 'final_equity', '1.00000000'), ['summary']),
    ('recalc-fill-cash-after', 'two-fills',
     lambda e: edit_csv(e / 'paper' / 'fills.csv', 1, 'cash_after', '1.00000000'), ['fills.csv']),
    ('recalc-equity-drawdown', 'two-fills',
     lambda e: edit_csv(e / 'paper' / 'equity.csv', 3, 'drawdown', '0.12345678'), ['equity.csv']),
    ('recalc-signal-target', 'two-fills',
     lambda e: edit_csv(e / 'paper' / 'signals.csv', 0, 'target_base', '0.00900000'), ['orders.csv', 'fills.csv']),
    ('recalc-order-dropped', 'two-fills',
     lambda e: drop_last_row(e / 'paper' / 'orders.csv'), ['orders.csv']),
    ('recalc-order-qty', 'two-fills',
     lambda e: edit_csv(e / 'paper' / 'orders.csv', 0, 'qty', '0.01000002'), ['orders.csv']),
]


def base_of(case):
    """以某个正例为底时的合成参数：(收盘价, 延迟, latency)。"""
    if case is None:
        return BASE_CLOSES, BASE_DELAYS, 0
    c = next(c for c in CASES if c[0] == case)
    return c[1], c[2], (c[4].get('latency', 0) if len(c) > 4 else 0)


def main():
    out = HERE / 'selftest'
    guard(out)
    if not BIN.is_file():
        sys.exit('找不到 %s：先在仓库根执行 go build -o bin/quay ./cmd/quay' % BIN)
    report, good = ['bin/quay sha256=%s' % sha(BIN), 'check.py sha256=%s' % sha(HERE / 'check.py')], True

    def line(name, text):
        report.append('%-26s %s' % (name, text))

    # 一、端到端：正例
    for case in CASES:
        name, closes, delays, want = case[:4]
        extra = case[4] if len(case) > 4 else {}
        evidence = out / name
        build(evidence, closes, delays, latency=extra.get('latency', 0))
        rc, text = check(evidence)
        verdict = re.search(r'^核对结论：(.+?)（', text, re.M)
        category = re.search(r'^\[记录\] *订单结果的类别 *(.*?) *$', text, re.M)
        count = re.search(r'^硬判据 (\d+) 条（其中空过 (\d+) 条），失败 (\d+) 条；(.*)$', text, re.M)
        res = results_of(evidence)
        empty = [r['name'] for r in res if r['kind'] == '空过']
        passed = [r['name'] for r in res if r['kind'] == '硬判据' and r['ok']]
        lack = ['（应空过）' + m for m in extra.get('vacuous', []) if not any(m in n for n in empty)] + \
               ['（应检验到）' + m for m in extra.get('exercised', []) if not any(m in n for n in passed)]
        oks = (rc == 0 and verdict and verdict.group(1) == '通过' and category and want in category.group(1)
               and count and count.group(4) == '全部条目跑完' and not lack)
        good = good and bool(oks)
        line(name, 'check 退出 %d，%s；类别：%s；空过 %s 条%s' % (
            rc, ('%s，硬判据 %s 条、失败 %s，%s' % (verdict.group(1), count.group(1), count.group(3), count.group(4))) if (verdict and count) else '没有结论',
            category.group(1) if category else '没找到', count.group(2) if count else '?',
            '' if not lack else '；没满足：' + '、'.join(lack)))
        if not oks:
            report.append(text)
        # 二、重算函数对同一份行情：不符应为 0
        _, bad = recalc_of(evidence, evidence / 'capture' / 'bars.csv')
        wrong = sum(len(v) for v in bad.values())
        good = good and wrong == 0
        line('', '重算不符 %d 处%s' % (wrong, '' if not wrong else '：' + '；'.join(x for v in bad.values() for x in v)[:300]))

    # 一、端到端：改坏的证据
    for entry in TAMPERS:
        name, replays_first, tamper, must_fail = entry[:4]
        evidence = out / name
        closes, delays, latency = base_of(entry[4] if len(entry) > 4 else None)
        build(evidence, closes, delays, latency=latency)
        if replays_first:
            check(evidence)                # 先原样核对一遍，让脚本生成 replay-1、replay-2；这一遍的结论不看
        tamper(evidence)
        rc, text = check(evidence)
        failed = [r['name'] for r in results_of(evidence) if r['kind'] == '硬判据' and not r['ok']]
        missing = [m for m in must_fail if not any(m in f for f in failed)]      # 失败条目的名字从 check.json 取，不从排版过的文本里抠
        oks = rc == 1 and failed and not missing and '核对结论：不通过' in text
        good = good and bool(oks)
        line(name, 'check 退出 %d，%s；拦住它的条目：%s' % (
            rc, '已拦下' if oks else '没拦住', '；'.join(f for f in failed if any(m in f for m in must_fail)) or '没有'
            + ('' if not missing else '；没出现的：' + '、'.join(missing))))
        if not oks:
            report.append(text)
    packed = out / 'packed-refuses'                          # 已打包的证据目录：脚本应拒绝运行
    build(packed, BASE_CLOSES, BASE_DELAYS)
    (packed / 'SHA256SUMS').write_text('')
    rc, text = check(packed)
    oks = rc == 2 and '已经打包' in text and not (packed / 'check.txt').exists()
    good = good and bool(oks)
    line('packed-refuses', 'check 退出 %d，%s' % (rc, '已拒绝运行' if oks else '没有拒绝'))

    # 二、重算函数：四种专门造的样本，不符应为 0，指定的类别要检验到
    for name, bars, config, signals, expect in SPECIALS:
        evidence = out / name
        build_raw(evidence, bars, config, signals)
        want, bad = recalc_of(evidence, evidence / 'data' / 'bars.csv')
        wrong = sum(len(v) for v in bad.values())
        lack = ['%s 只有 %d 个' % (k, want['covered'][k]) for k, n in expect.items() if want['covered'][k] < n]
        oks = wrong == 0 and not lack
        good = good and bool(oks)
        line(name, '重算不符 %d 处；检验到：%s%s' % (
            wrong, '、'.join('%s %d' % (k, n) for k, n in want['covered'].items() if n),
            '' if not lack else '；没检验到：' + '、'.join(lack)))
        for ledger, items in bad.items():
            report.extend(['    %s %s' % (ledger, x) for x in items])

    # 二、重算函数：改坏账本后应报出不符
    for name, source, tamper, must_bad in RECALC_TAMPERS:
        evidence = out / name
        if source == 'two-fills':
            build(evidence, BASE_CLOSES, BASE_DELAYS)
            bars_path = evidence / 'capture' / 'bars.csv'
        else:
            spec = next(s for s in SPECIALS if s[0] == source)
            build_raw(evidence, spec[1], spec[2], spec[3])
            bars_path = evidence / 'data' / 'bars.csv'
        tamper(evidence)
        _, bad = recalc_of(evidence, bars_path)
        flagged = [k for k, v in bad.items() if v]
        missing = [m for m in must_bad if m not in flagged]
        oks = bool(flagged) and not missing
        good = good and bool(oks)
        line(name, '重算%s；报出不符的账本：%s' % ('已拦下' if oks else '没拦住', '、'.join(flagged) or '没有'
                                              + ('' if not missing else '；没报出：' + '、'.join(missing))))
        if not oks:
            report.extend(['    %s %s' % (k, x) for k, v in bad.items() for x in v])

    (out / 'summary.txt').write_text('\n'.join(report) + '\n', encoding='utf-8')
    sys.stdout.write('\n'.join(report) + '\n')
    return 0 if good else 1


if __name__ == '__main__':
    sys.exit(main())
