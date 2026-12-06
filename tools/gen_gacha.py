#!/usr/bin/env python3
"""Rebuild the Gacha master table (m!42), which the device cache never saved.

Writes internal/gamedata/gacha.json: {"header": [...], "rows": [[...]], "banners": [...]}.
The server loads it in master.ApplyOverrides in place of the empty Gacha table.

Only data already in the repo is used:
- the cached main visuals ui/gacha/mainvisual/gachaimage_gchNNNN (notes/asset_inventory.json),
- MyPageBanner (myPageBannerId NNNN -> link {"sceneId":"Gacha","options":{"GachaGroupId":G}}),
- InformationVisual (info_gachaimage_gchNNNN -> the banner's real name),
- GachaTable / GachaUnitEmission (pickup tables are found by their rateUp ★5 units, whose
  crownName + name appear in the banner name).
- ShopGoods area 8 (GachaPoint, shopAreaId = priceId = gachaPointId): each pickup's point shop is the
  one whose units are exactly the table's rateUp units. A banner and its rerun (復刻) match two
  shops; the rerun takes the later one. 感謝ガチャ uses shop 169 (every ★5 at 100 points; its banner
  says 「100連引いて欲しいユニット」). Points per pull are the server's (1, a guess).

So visual id = banner id = MyPageBanner id, gachaGroupId comes from the home-screen banner,
and each banner gets a single pull and a 10-pull (last pull from the next table, ★4+).
Prices and the daily gachas' details are guesses (marked below); the real ones are unknown.

Run: python3 tools/gen_gacha.py
"""
import json
import time
import os
import re
from collections import defaultdict

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, 'internal', 'gamedata', 'gacha.json')

# GachaMasterData field order (dump.cs, TypeDefIndex 6708).
HEADER = ['gachaId', 'gachaGroupId', 'gachaBannerId', 'gachaMainVisualId', 'gachaDecorationId',
          'gachaBuyKind', 'buyValue1', 'gachaCategory', 'name', 'description', 'priceKind', 'priceId',
          'priceAmount', 'buyableCondition', 'buyableConditionValue1', 'buyableConditionValue2',
          'buyableCycleKind', 'buyableLimitCount', 'buyableTermKind', 'buyableTermValue1',
          'buyableTermValue2', 'gachaTableId', 'tenTimesLastGachaTableId', 'tenTimesGachaBonusGroupId',
          'bannerPriority', 'saleGroupId', 'cautionId', 'extraProcessKind', 'reelGroupId', 'gachaPointId',
          'badgeShowMode']

SINGLE, TEN = 1, 2                       # GachaBuyKind
SPECIAL, PICKUP, ETC = 1, 2, 3           # GachaCategory
STONE, MONEY, TICKET = 1, 2, 4           # PriceKind (1 = PaymentStone; the server takes free stones)
ONCE_A_DAY = 3                           # GachaDecorationId.OnceADayOnly
DAILY = 1                                # BuyableCycleKind
ABSOLUTE = 1                             # BuyableTermKind
FAR_FUTURE = 32503647600.0               # the end time MyPageBanner uses for permanent banners
STONE_SINGLE, STONE_TEN = 300, 3000      # guess: real prices unknown


def load(name):
    with open(os.path.join(ROOT, 'data', 'master', name + '.json')) as f:
        return json.load(f)['rows']


def norm(s):
    return re.sub(r'\s', '', s)


def main():
    inv = json.load(open(os.path.join(ROOT, 'notes', 'asset_inventory.json')))
    names = [x['name'] if isinstance(x, dict) else x for x in (inv if isinstance(inv, list) else inv.get('bundles', inv))]
    visuals = sorted(int(m.group(1)) for n in names
                     if (m := re.search(r'ui/gacha/mainvisual/gachaimage_gch(\d+)', n)))
    units = {r['unitId']: r for r in load('Unit')}
    tables = {r['gachaTableId']: r for r in load('GachaTable')}
    emis = defaultdict(list)
    for r in load('GachaUnitEmission'):
        emis[r['gachaUnitEmissionGroupId']].append(r)
    groups = {}
    for r in load('MyPageBanner'):
        link = json.loads(r['link'])
        if link.get('sceneId') == 'Gacha':
            groups[r['myPageBannerId']] = (link['options']['GachaGroupId'], r['showPriority'])
    titles = {}
    for r in load('InformationVisual'):
        m = re.search(r'gch(\d+)', r['imageFileName'])
        if m:
            titles[int(m.group(1))] = r['name']

    def pickup_tables(title):
        t = norm(title)
        hits = []
        for tid, row in sorted(tables.items()):
            ru = [units[x['unitId']] for x in emis[row['gachaUnitEmissionGroupId']]
                  if x['rateUp'] and x['unitId'] in units and units[x['unitId']]['unitRarityId'] == 5]
            if ru and all(norm(u['crownName']) in t and norm(u['name']) in t for u in ru) and tid % 10 == 1:
                hits.append(tid)
        return hits

    point_shops = defaultdict(set)
    for r in load('ShopGoods'):
        if r['shopAreaKind'] == 8:
            point_shops[r['shopAreaId']].add(r['rewardId'])

    def point_shop(t1, rerun):
        up = {x['unitId'] for x in emis[tables[t1]['gachaUnitEmissionGroupId']] if x['rateUp']}
        exact = sorted(a for a, us in point_shops.items() if up and us == up)
        if not exact:
            return 0
        return exact[-1] if rerun else exact[0]

    def last_table(t1):
        t2 = tables.get(t1 + 1)
        return t1 + 1 if t2 and t2['unitStar3EmissionRate'] == 0 else t1

    rows, banners = [], []

    def add(visual, group, name, category, priority, buttons, decoration=0, bonus=0, point=0):
        for k, b in enumerate(buttons, 1):
            cycle, limit = (DAILY, 1) if b.get('daily') else (0, -1)  # negative limit = unlimited
            rows.append([group * 10 + k, group, visual, visual, decoration, b['kind'],
                         10 if b['kind'] == TEN else 1, category, name, name, b['price'][0], b['price'][1],
                         b['price'][2], 0, 0, 0, cycle, limit, ABSOLUTE, 0.0, FAR_FUTURE, b['table'],
                         b.get('last', b['table']) if b['kind'] == TEN else 0, bonus if b['kind'] == TEN else 0,
                         priority, 0, 0, b.get('extra', 0), 0, point, 0])
        banners.append({'visual': visual, 'group': group, 'name': name,
                        'tables': sorted({b['table'] for b in buttons}), 'gachaPointId': point})

    def stone(t1):
        return [{'kind': SINGLE, 'price': (STONE, 0, STONE_SINGLE), 'table': t1},
                {'kind': TEN, 'price': (STONE, 0, STONE_TEN), 'table': t1, 'last': last_table(t1)}]

    # Permanent / ticket gachas (gacha ids 1-5 and 10 in GachaTable: tables 11, 21/22, 51, 101).
    # Visuals 1, 2, 3 and 5 show "1日1回限定 PACガチャ", "ガチャチケット専用ガチャ",
    # "10連ガチャチケット専用ガチャ" and "★5確定ガチャチケット専用ガチャ".
    add(1, 1, '1日1回限定！PACガチャ', ETC, 10,
        [{'kind': SINGLE, 'price': (MONEY, 0, 0), 'table': 11, 'daily': True}], decoration=ONCE_A_DAY)  # price: guess (free)
    add(2, 2, 'ガチャチケット専用ガチャ', ETC, 30, [{'kind': SINGLE, 'price': (TICKET, 1, 1), 'table': 21}])
    add(3, 3, '10連ガチャチケット専用ガチャ', ETC, 29, [{'kind': TEN, 'price': (TICKET, 4, 1), 'table': 21, 'last': 22}])
    add(5, 5, '★5確定ガチャチケット専用ガチャ', ETC, 28, [{'kind': SINGLE, 'price': (TICKET, 3, 1), 'table': 51}])
    if 84 in visuals:  # "1日1回限定！ボーナスガチャ" (group 10, table 101; bonus group 10 = 10 master cores)
        add(84, 10, titles.get(84, 'ボーナスガチャ'), SPECIAL, 1500,
            [{'kind': TEN, 'price': (STONE, 0, STONE_TEN // 2), 'table': 101, 'daily': True}],
            decoration=ONCE_A_DAY, bonus=10)  # price: guess (half)
    if 418 in visuals:  # "感謝ガチャ": the newest full pool (79 ★5), no pickup
        add(418, groups[418][0], titles.get(418, '感謝ガチャ'), SPECIAL, 2000, stone(14851), point=169)

    # Pickup banners: every cached visual whose name has a costume + character with a matching table.
    skipped = []
    for v in visuals:
        if v not in groups or v not in titles or v in (1, 84, 418):
            continue
        group, _ = groups[v]
        title = titles[v]
        hits = pickup_tables(title) if 'ピックアップ' in title else []
        # Reruns match the original's table too: take the newest table not after this group.
        hits = [t for t in hits if t <= group * 10 + 9]
        if not hits:
            skipped.append((v, group, title))
            continue
        add(v, group, title, PICKUP, group, stone(max(hits)), point=point_shop(max(hits), '復刻' in title))

    # The client only downloads a table whose versionCode went UP (collectNotAppliedMasterData); the
    # server derives it from "revision": kept while the rows are unchanged, else minutes since 1970.
    revision = int(time.time() // 60)
    try:
        prev = json.load(open(OUT))
        if prev.get('revision') and prev.get('header') == HEADER and prev.get('rows') == json.loads(json.dumps(rows)):
            revision = prev['revision']
    except (OSError, ValueError):
        pass
    out = {'revision': revision, 'header': HEADER, 'rows': rows, 'banners': banners,
           'skipped': [{'visual': v, 'group': g, 'name': n} for v, g, n in skipped]}
    with open(OUT, 'w') as f:
        json.dump(out, f, ensure_ascii=False, indent=1)
    print(f'{len(banners)} banners, {len(rows)} gacha rows -> {os.path.relpath(OUT, ROOT)}; '
          f'{len(skipped)} cached visuals without a known table; '
          f'{sum(1 for b in banners if b["gachaPointId"])} with a point shop')
    for b in banners:
        if b['gachaPointId'] == 0 and b['group'] > 10 and b['name'] != '感謝ガチャ':
            print('  no point shop:', b['group'], b['name'])


if __name__ == '__main__':
    main()
