"""Extract every cached asset bundle into plain files.

Usage:
  python3 extract_assets.py <UnityCache/Shared> <out-dir> [-j N] [--only PREFIX ...] [--force]

Per bundle `<name>.assetbundle` (newest cached version if several) writes into
`<out>/<name>/`:
  Texture2D      -> <name>.png
  Sprite         -> <name>.png, only when it is a sub-rectangle of its texture (atlases)
  AudioClip      -> <name>.ogg (FMOD-decoded, re-encoded with ffmpeg libvorbis q6; .wav if no ffmpeg)
  TextAsset      -> raw bytes; keeps the name's own extension (.mp4, .evsc, .strd), else .bytes
  MonoBehaviour  -> <name>.json (type tree) when readable
Other object types (GameObject, Material, Shader, ...) are counted, not exported.
A `.done` marker holding the Hash128 makes reruns skip finished bundles.
Results go to <out>/_extract_log.json.
Needs UnityPy (+ texture2ddecoder, fmod_toolkit) on PYTHONPATH, e.g. PYTHONPATH=.pydeps.
"""
import argparse
import collections
import json
import multiprocessing as mp
import os
import re
import shutil
import subprocess
import sys

FFMPEG = shutil.which('ffmpeg')
SAFE = re.compile(r'[\\/:*?"<>|\x00-\x1f]')


def find_bundles(root, only):
    """-> {bundle name: (hash128, __data path)} choosing the newest version."""
    found = {}
    starts = sorted({os.path.join(root, p.rsplit('/', 1)[0]) if '/' in p else root for p in only}) or [root]
    walk = (x for s in starts for x in os.walk(s))
    seen = set()
    for dp, dns, fns in walk:
        if '__data' not in fns or dp in seen:
            continue
        seen.add(dp)
        rel = os.path.relpath(dp, root).replace(os.sep, '/')
        name, h = rel.rsplit('/', 1)
        if only and not any(name.startswith(p) for p in only):
            continue
        p = os.path.join(dp, '__data')
        mt = os.path.getmtime(p)
        if name not in found or mt > found[name][2]:
            found[name] = (h, p, mt)
    return {k: v[:2] for k, v in found.items()}


def out_dir_for(out, name):
    return os.path.join(out, name[:-len('.assetbundle')] if name.endswith('.assetbundle') else name)


def uniq(path, used):
    base, ext = os.path.splitext(path)
    n, p = 1, path
    while p in used:
        n += 1
        p = f'{base}_{n}{ext}'
    used.add(p)
    return p


def write_audio(clip, d, used, counts):
    for nm, wav in clip.samples.items():
        stem = SAFE.sub('_', os.path.splitext(nm)[0])
        if FFMPEG:
            p = uniq(os.path.join(d, stem + '.ogg'), used)
            r = subprocess.run([FFMPEG, '-v', 'error', '-y', '-f', 'wav', '-i', 'pipe:0',
                                '-c:a', 'libvorbis', '-q:a', '6', p], input=wav, capture_output=True)
            if r.returncode != 0:
                raise RuntimeError('ffmpeg: ' + r.stderr.decode(errors='replace')[:200])
        else:
            p = uniq(os.path.join(d, stem + '.wav'), used)
            open(p, 'wb').write(wav)
        counts['audio'] += 1


def extract_one(job):
    import UnityPy  # imported in the worker
    name, h, src, out, force = job
    d = out_dir_for(out, name)
    marker = os.path.join(d, '.done')
    if not force and os.path.exists(marker) and open(marker).read().strip() == h:
        return name, 'skip', {}, []
    os.makedirs(d, exist_ok=True)
    counts, errs, used = collections.Counter(), [], set()
    try:
        env = UnityPy.load(src)
    except Exception as e:  # noqa: BLE001
        return name, 'error', {}, [f'load: {e}']
    objs = list(env.objects)
    tex_size = {}
    for o in objs:
        if o.type.name == 'Texture2D':
            try:
                t = o.read()
                tex_size[o.path_id] = (t.m_Name, t.m_Width, t.m_Height)
            except Exception:  # noqa: BLE001
                pass
    for o in objs:
        tn = o.type.name
        try:
            if tn == 'Texture2D':
                t = o.read()
                if t.m_Width == 0 or t.m_Height == 0:
                    continue
                t.image.save(uniq(os.path.join(d, SAFE.sub('_', t.m_Name) + '.png'), used))
                counts['texture'] += 1
            elif tn == 'Sprite':
                s = o.read()
                tex = s.m_RD.texture
                ts = tex_size.get(tex.path_id) if tex and tex.file_id == 0 else None
                r = s.m_Rect
                if ts and ts[0] == s.m_Name and abs(r.width - ts[1]) < 1 and abs(r.height - ts[2]) < 1:
                    continue  # whole-texture sprite: the texture PNG already covers it
                s.image.save(uniq(os.path.join(d, SAFE.sub('_', s.m_Name) + '.png'), used))
                counts['sprite'] += 1
            elif tn == 'AudioClip':
                write_audio(o.read(), d, used, counts)
            elif tn == 'TextAsset':
                t = o.read()
                b = t.m_Script
                if isinstance(b, str):
                    b = b.encode('utf-8', 'surrogateescape')
                nm = SAFE.sub('_', t.m_Name)
                if not os.path.splitext(nm)[1]:
                    nm += '.bytes'
                open(uniq(os.path.join(d, nm), used), 'wb').write(bytes(b))
                counts['text'] += 1
            elif tn == 'MonoBehaviour':
                try:
                    tree = o.read_typetree()
                except Exception:  # noqa: BLE001
                    counts['mono_unreadable'] += 1
                    continue
                nm = SAFE.sub('_', tree.get('m_Name') or f'mono_{o.path_id}')
                json.dump(tree, open(uniq(os.path.join(d, nm + '.json'), used), 'w'),
                          ensure_ascii=False, indent=1, default=str)
                counts['mono'] += 1
            elif tn != 'AssetBundle':
                counts['other:' + tn] += 1
        except Exception as e:  # noqa: BLE001
            errs.append(f'{tn} {o.path_id}: {type(e).__name__}: {e}'[:300])
    if not errs:
        open(marker, 'w').write(h)
    return name, 'ok' if not errs else 'partial', dict(counts), errs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('root')
    ap.add_argument('out')
    ap.add_argument('-j', type=int, default=max(1, (os.cpu_count() or 2) - 1))
    ap.add_argument('--only', nargs='*', default=[])
    ap.add_argument('--force', action='store_true')
    a = ap.parse_args()
    bundles = find_bundles(a.root, a.only)
    print(f'{len(bundles)} bundles, {a.j} workers, audio -> {"ogg" if FFMPEG else "wav"}', flush=True)
    jobs = [(n, h, p, a.out, a.force) for n, (h, p) in sorted(bundles.items())]
    log_path = os.path.join(a.out, '_extract_log.json')
    log = json.load(open(log_path)) if os.path.exists(log_path) else {}
    total = collections.Counter()
    status = collections.Counter()
    with mp.Pool(a.j, maxtasksperchild=200) as pool:
        for i, (name, st, counts, errs) in enumerate(pool.imap_unordered(extract_one, jobs, chunksize=4), 1):
            status[st] += 1
            if st != 'skip':
                log[name] = {'status': st, 'hash128': bundles[name][0], 'counts': counts, 'errors': errs}
                total.update(counts)
            if errs:
                print(f'  ! {name}: {errs[0]}', flush=True)
            if i % 500 == 0:
                print(f'  {i}/{len(jobs)} {dict(status)}', flush=True)
                json.dump(log, open(log_path, 'w'), indent=1, ensure_ascii=False)
    os.makedirs(a.out, exist_ok=True)
    json.dump(log, open(log_path, 'w'), indent=1, ensure_ascii=False)
    print('status:', dict(status))
    print('exported:', dict(total))


if __name__ == '__main__':
    sys.exit(main())
