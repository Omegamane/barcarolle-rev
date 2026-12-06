#!/usr/bin/env python3
"""Author a replacement Mission master table (m!40), which the device cache never saved.

Writes internal/gamedata/mission.json ({"header", "rows"}), loaded by master.ApplyOverrides.

Unlike the Gacha table this is NOT a reconstruction: the original missions are lost. Only the
id scheme follows the surviving AdviceMission rows (101-103 daily, 201-204 weekly special-quest
runs "10 / 20 times", 6xxx main quest). Everything else (names, thresholds, rewards) is authored
here to give the mission screen sensible content. Progress is computed by the client
(MissionProgressUtility.calculateProgressRate*), so the values must follow its parameter order:

  completionValue1..5 = the condition's parameters in signature order, e.g.
  MainQuestClear(chapterId, episodeId, -, endChapterId): episode 0 + endChapter 0 = every
      episode of the chapter; UnitObtained(rarity, mana, count); UnitEnhancement(rarity, mana,
      level, count, type); EquipmentObtained(rarity, kind, count); EquipmentEnhancement(rarity,
      kind, level, count); PotentialOpen(openCount, mana, type, unitCount); UserLevelReached(level);
      TotalLoginDaysReached(days); Day*/Week*(count). 0 = any rarity / element / type.
  Day*/Week* read DailyUserData / WeeklyUserData, TotalLoginDays OwnerRecordUserData: the server
  keeps those counters (internal/server/mission.go).

Run: python3 tools/gen_missions.py
"""
import json
import os
import time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, 'internal', 'gamedata', 'mission.json')

# MissionMasterData field order (dump.cs, TypeDefIndex 6735).
HEADER = ['missionId', 'name', 'description', 'occurrenceCondition', 'occurrenceValue', 'completionCondition',
          'completionValue1', 'completionValue2', 'completionValue3', 'completionValue4', 'completionValue5',
          'growthRate1', 'growthRate2', 'growthRate3', 'growthRate4', 'growthRate5', 'rewardKind', 'rewardId',
          'rewardAmount', 'missionCategory', 'missionControlKind', 'progressShowMode', 'challengableStartTime',
          'challengableEndTime', 'showPriority', 'link']

# MissionCompletionCondition
MAIN_QUEST, UNIT_OBTAINED, UNIT_ENH, EQUIP_OBTAINED, EQUIP_ENH, USER_LEVEL, LOGIN_DAYS = 2, 3, 4, 5, 6, 7, 8
POTENTIAL = 29
DAY_SPECIAL, DAY_GACHA, DAY_EQUIP_ENH = 1004, 1005, 1006
WEEK_SPECIAL, WEEK_EQUIP_ENH = 2004, 2006
# MissionCategory / MissionControlKind / MissionProgressShowMode
DAILY, TOTAL, WEEKLY = 1, 2, 4
ONCE, C_DAILY, C_WEEKLY = 1, 3, 4
SHOW_TOTAL = 1
AFTER = 1  # MissionOccurrenceCondition.MissionCompleted (occurrenceValue = the previous mission)
# RewardKind
MONEY, AP_POTION, TICKET, EXCHANGE, STONE, BOOST = 3, 8, 10, 11, 13, 15
FAR_FUTURE = 32503647600.0


def link(scene):
    return json.dumps({'sceneId': scene, 'options': {}}, separators=(',', ':')) if scene else ''


def main():
    chapters = json.load(open(os.path.join(ROOT, 'data', 'master', 'MainQuestChapter.json')))['rows']
    rows = []
    prio = [100000]

    def add(mid, name, desc, cond, values, reward, category, control, scene='', after=0):
        v = (list(values) + [0] * 5)[:5]
        prio[0] -= 1
        rows.append([mid, name, desc, AFTER if after else 0, after, cond, *v, 0, 0, 0, 0, 0, *reward,
                     category, control, SHOW_TOTAL, 0.0, FAR_FUTURE, prio[0], link(scene)])

    def ladder(base, cond, steps, make, scene):
        prev = 0
        for i, (values, name, desc, reward) in enumerate(make(steps)):
            add(base + i, name, desc, cond, values, reward, TOTAL, ONCE, scene, prev)
            prev = base + i

    # Daily (ids from AdviceMission: 101-103).
    add(101, 'ガチャを1回引こう', 'ガチャを1回引く', DAY_GACHA, [1], (STONE, 0, 50), DAILY, C_DAILY, 'Gacha')
    add(102, '装備を強化しよう', '装備を1回強化する', DAY_EQUIP_ENH, [1], (MONEY, 0, 10000), DAILY, C_DAILY, 'EquipEnhance')
    add(103, 'SPクエストを3回クリアしよう', 'SPクエストを3回クリアする', DAY_SPECIAL, [3], (AP_POTION, 1, 1), DAILY, C_DAILY,
        'QuestSpecialSelect')
    # Weekly (201-204: special quest runs, the advice mentions 10 and 20).
    for i, n in enumerate((5, 10, 15, 20)):
        add(201 + i, f'SPクエストを{n}回クリアしよう', f'今週SPクエストを{n}回クリアする', WEEK_SPECIAL, [n],
            (STONE, 0, 50 * (i + 1)), WEEKLY, C_WEEKLY, 'QuestSpecialSelect')
    add(205, '装備を10回強化しよう', '今週装備を10回強化する', WEEK_EQUIP_ENH, [10], (MONEY, 0, 50000), WEEKLY, C_WEEKLY,
        'EquipEnhance')

    # Total: main quest chapters (6001+), each unlocked by the previous one.
    prev = 0
    for ch in chapters:
        n = ch['mainQuestChapterId']
        add(6000 + n, f'第{n}章「{ch["name"]}」をクリアしよう', f'メインクエスト第{n}章のエピソードをすべてクリアする',
            MAIN_QUEST, [n, 0, 0, 0], (STONE, 0, 300), TOTAL, ONCE, 'QuestMainChapterSelect', prev)
        prev = 6000 + n

    # Feature unlocks (4001-4004): the ids are fixed by the tables that gate on them (ExpeditionBasicSettings
    # and ForgingBasicSettings 4001, TowerQuestBasicSettings 4002, BossQuestGroup 4003 for 3 groups and 4004 for
    # 12); the client opens a feature when the mission's progress rate reaches 1. The conditions are lost.
    # 4001 = chapter 1: its last battle (episode 114) is the リーリヤ boss, and AdviceMission 4001 says
    # 「リーリヤの野郎……ぶっ飛ばしてやるのよさ！」, followed by 3001 「探索が解放されたのよさ！」. 4002-4004 =
    # chapters 2-4 is a guess (the user chose story milestones, 2026-12-06).
    for mid, n, name, what in ((4001, 1, '探索・鍛造を解放しよう', '探索と鍛造'),
                               (4002, 2, 'アーク防衛戦を解放しよう', 'アーク防衛戦'),
                               (4003, 3, 'ボスバトルを解放しよう', 'ボスバトル（ウィング3種）'),
                               (4004, 4, 'すべてのボスバトルを解放しよう', 'すべてのボスバトル')):
        add(mid, name, f'メインクエスト第{n}章をクリアする（{what}が解放されます）', MAIN_QUEST, [n, 0, 0, 0],
            (STONE, 0, 100), TOTAL, ONCE, 'QuestMainChapterSelect')

    ladder(7001, USER_LEVEL, (5, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100), lambda s: [
        ([lv], f'ランク{lv}に到達しよう', f'ランクを{lv}まで上げる', (STONE, 0, 100 if lv < 50 else 200)) for lv in s], '')
    ladder(7101, LOGIN_DAYS, (3, 7, 14, 30, 50, 100, 200, 365), lambda s: [
        ([d], f'累計{d}日ログインしよう', f'累計ログイン日数{d}日を達成する', (STONE, 0, 100 if d < 30 else 300)) for d in s], '')
    ladder(7201, UNIT_OBTAINED, (5, 10, 20, 30, 50, 80, 113), lambda s: [
        ([0, 0, c], f'ユニットを{c}種類集めよう', f'ユニットを{c}種類所持する', (TICKET, 1, 1) if c < 50 else (TICKET, 4, 1))
        for c in s], 'Gacha')
    ladder(7301, UNIT_OBTAINED, (1, 5, 10, 20, 30), lambda s: [
        ([5, 0, c], f'★5ユニットを{c}種類集めよう', f'★5ユニットを{c}種類所持する', (STONE, 0, 300)) for c in s], 'Gacha')
    ladder(7401, UNIT_ENH, (10, 30, 50, 80, 100), lambda s: [
        ([0, 0, lv, 1, 0], f'ユニットをLv{lv}まで強化しよう', f'Lv{lv}以上のユニットを1体育てる', (MONEY, 0, lv * 1000))
        for lv in s], 'UnitEnhance')
    ladder(7501, EQUIP_OBTAINED, (10, 30, 50, 100), lambda s: [
        ([0, 0, c], f'装備を{c}種類集めよう', f'装備を{c}種類所持する', (MONEY, 0, c * 500)) for c in s], '')
    ladder(7601, EQUIP_ENH, (10, 20, 30, 40), lambda s: [
        ([0, 0, lv, 1], f'装備をLv{lv}まで強化しよう', f'Lv{lv}以上の装備を1つ育てる', (MONEY, 0, lv * 1000)) for lv in s],
           'EquipEnhance')
    ladder(7701, POTENTIAL, (5, 10, 20, 30), lambda s: [
        ([n, 0, 0, 1], f'機能を{n}個解放しよう', f'1体のユニットの機能を{n}個解放する', (EXCHANGE, 15, n * 20)) for n in s],
           'UnitEnhance')

    # The client only downloads a table whose versionCode went UP (collectNotAppliedMasterData), and the
    # server derives it from "revision": keep it while the rows are unchanged, else minutes since 1970.
    revision = int(time.time() // 60)
    try:
        prev = json.load(open(OUT))
        if prev.get('revision') and prev.get('header') == HEADER and prev.get('rows') == json.loads(json.dumps(rows)):
            revision = prev['revision']
    except (OSError, ValueError):
        pass
    with open(OUT, 'w') as f:
        json.dump({'revision': revision, 'header': HEADER, 'rows': rows,
                   'note': 'authored replacement, not the original missions'},
                  f, ensure_ascii=False, indent=1)
    print(f'{len(rows)} missions -> {os.path.relpath(OUT, ROOT)}')


if __name__ == '__main__':
    main()
