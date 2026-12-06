"""Turn the extracted adventure scripts into a readable, ordered story archive.

Usage: python3 export_story.py <extracted assets dir> <data/master> <out dir>

Reads <assets>/adventure/eventdata/eventdataNNNNNNN.evsc/*.evsc and the matching
adv_str_NNNNNNN.strd synopsis, where NNNNNNN = adventureId zero-padded to 7.
Groups by the master tables that reference adventure ids:
  main/     MainQuestEpisode.openingAdventureId    (1000xxx), by chapter
  event/    RaidEventStory.openingAdventureId       (2000xxx), by raid event
  cooking/  CookingEpisode.adventureId              (3000xxx), by character
  harem/    Harem.adventureId                       (unit episodes), by unit
  other/    scripts no table references
Writes one .txt per script, a README index, and story.json (all scripts decoded,
for a future viewer).
"""
import datetime
import glob
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(__file__))
import evsc  # noqa: E402
import strl  # noqa: E402

assets, master, out = sys.argv[1:4]
SAFE = re.compile(r'[\\/:*?"<>|\x00-\x1f]')


def table(name):
    return json.load(open(os.path.join(master, name + '.json'), encoding='utf-8'))['rows']


def first(pattern):
    g = glob.glob(pattern)
    return g[0] if g else None


def load_script(adv_id):
    n = f'{adv_id:07d}'
    p = first(os.path.join(assets, 'adventure/eventdata', f'eventdata{n}.evsc', '*.evsc'))
    s = first(os.path.join(assets, 'adventure/adv_str_data', f'adv_str_{n}.strd', '*.strd'))
    sc = evsc.parse(open(p, 'rb').read()) if p else None
    syn = '\n'.join(x['text'] for x in strl.parse(open(s, 'rb').read())) if s else ''
    return sc, syn


# voice id -> clip name
fmt = {r['voiceFormatId']: r for r in table('SoundVoiceFormat')}


def _fmt(tmpl, a1, a2):
    def rep(m):
        v = a1 if m.group(1) == '1' else a2
        spec = m.group(2)
        return f'{v:0{int(spec[1:])}d}' if spec and spec[0] == 'D' else str(v)
    return re.sub(r'\{([12])(?::(\w+))?\}', rep, tmpl)


voices = {}
for r in table('SoundVoice'):
    f = fmt.get(r['formatId'])
    if f:
        voices[r['soundVoiceId']] = f"{f['directoryPath']}/{_fmt(f['assetDataName'], r['argument1'], r['argument2'])}"

groups = []  # (folder, sort key, file stem, title, adv id)
units = {u['unitId']: u for u in table('Unit')}
chars = {c['characterId']: c for c in table('UnitCharacter')}
chap = {c['mainQuestChapterId']: c['name'] for c in table('MainQuestChapter')}
for e in table('MainQuestEpisode'):
    if e['openingAdventureId']:
        c = e['mainQuestChapterId']
        groups.append((f"main/{c:02d}_{chap.get(c, c)}", e['mainQuestEpisodeId'],
                       f"{e['mainQuestEpisodeId']}_{e['name']}", f"{chap.get(c, c)} - {e['name']}",
                       e['openingAdventureId']))
raid = {r['raidEventId']: r for r in table('RaidEvent')}
for s in table('RaidEventStory'):
    if s['openingAdventureId']:
        ev = raid.get(s['raidEventId'], {})
        start = ev.get('openStartTime')
        d = datetime.datetime.utcfromtimestamp(start + 9 * 3600).strftime('%Y-%m-%d') if start else ''
        groups.append((f"event/{s['raidEventId']:02d}_{d}", s['raidEventStoryId'],
                       f"{s['raidEventStoryId']}_{s['name']}", f"Raid event {s['raidEventId']} - {s['name']}",
                       s['openingAdventureId']))
for e in table('CookingEpisode'):
    c = chars.get(e['characterId'], {}).get('name', e['characterId'])
    groups.append((f"cooking/{e['characterId']:02d}_{c}", e['episodeNumber'], f"{e['episodeNumber']}_{e['name']}",
                   e['name'], e['adventureId']))
for h in table('Harem'):
    u = units.get(h['unitId'], {})
    folder = f"harem/{h['unitId']:04d}_{u.get('crownName', '')}{u.get('name', '')}"
    groups.append((folder, h['haremEpisodeId'], f"episode{h['haremEpisodeId']}",
                   f"{u.get('crownName', '')} {u.get('name', '')} - Episode {h['haremEpisodeId']}", h['adventureId']))

referenced = {g[4] for g in groups}
for p in glob.glob(os.path.join(assets, 'adventure/eventdata', 'eventdata*.evsc')):
    n = int(re.search(r'eventdata(\d+)\.evsc$', p).group(1))
    if n not in referenced:
        groups.append(('other', n, f'{n:07d}', f'Adventure {n:07d}', n))

all_json, index, missing = {}, {}, []
for folder, key, stem, title, adv in sorted(groups, key=lambda g: (g[0], g[1])):
    sc, syn = load_script(adv)
    if sc is None:
        missing.append((folder, title, adv))
        continue
    d = os.path.join(out, *[SAFE.sub('_', x) for x in folder.split('/')])
    os.makedirs(d, exist_ok=True)
    text = evsc.render(sc, voice_name=voices.get, title=f'{title}  (adventure {adv:07d})')
    if syn:
        text = text.replace('\n', '\n\n> ' + syn.replace('\n', '\n> ') + '\n', 1)
    fn = SAFE.sub('_', stem) + '.txt'
    open(os.path.join(d, fn), 'w', encoding='utf-8').write(text)
    index.setdefault(folder, []).append((title, os.path.join(*[SAFE.sub('_', x) for x in folder.split('/')], fn), adv))
    all_json[f'{adv:07d}'] = {'title': title, 'group': folder, 'synopsis': syn, **evsc.to_json(sc)}

json.dump({'voices': voices, 'scripts': all_json}, open(os.path.join(out, 'story.json'), 'w', encoding='utf-8'),
          ensure_ascii=False)
with open(os.path.join(out, 'README.md'), 'w', encoding='utf-8') as f:
    f.write('# Grisaia Barcarolle X - story scripts\n\nGenerated by `tools/export_story.py`. '
            'Each file is one adventure script decoded from the game\'s EVSC bytecode. '
            'Dialogue is `Speaker「text」`; `; voice` gives the voice clip; '
            'stage directions are in [brackets].\n\n')
    for folder in sorted(index):
        f.write(f'## {folder}\n\n')
        for title, path, adv in index[folder]:
            f.write(f'- [{title}]({path.replace(" ", "%20")}) `{adv:07d}`\n')
        f.write('\n')
    if missing:
        f.write('## Not in the cache\n\nReferenced by master data but not downloaded on this device:\n\n')
        for folder, title, adv in missing:
            f.write(f'- {folder}: {title} `{adv:07d}`\n')
print(f'{len(all_json)} scripts written, {len(missing)} referenced but missing')
