"""Check a server log after a play session: what went wrong, what is new, what was covered.

usage: python3 tools/check_log.py [-from HH:MM] [-known GLOB] <server-DATE.jsonl> ...

Lists answers with an error code, server errors and undecodable or unknown requests, bundle 404s that no
earlier log has (-known, default logs/server-*.jsonl; art that was never cached always 404s), generic
answers to calls that aren't plain fetches, and the endpoints the game called that no earlier log has, or
still never called. Exit status 1 if there is an error code, a server error or a new 404.
"""
import argparse, collections, glob, json, os, sys

P = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
COMMON = {'platformType', 'ipAddress', 'loginSessionToken', 'fetchPolicy', 'supportDataFormat'}
# Generic answers known to be enough (the client ignores the reply and nothing has to be stored).
HARMLESS = {'InformationRead', 'GameTermsRead', 'OwnerStatusUpdate', 'OwnerActiveNotify'}


def records(files, start=''):
    for f in files:
        with open(f, encoding='utf-8') as fh:
            for n, line in enumerate(fh, 1):
                try:
                    r = json.loads(line)
                except ValueError:
                    print(f'{f}:{n}: not JSON (cut off while writing?)')
                    continue
                if r['ts'][11:16] >= start:
                    yield f'{os.path.basename(f)}:{n}', r


def endpoint(r):
    return r['path'][5:] if r['path'].startswith('/api/') else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument('-from', dest='start', default='', metavar='HH:MM', help='skip requests before this time of day')
    ap.add_argument('-known', default=os.path.join(P, 'logs/server-*.jsonl'), help='earlier logs to compare with')
    ap.add_argument('logs', nargs='+')
    a = ap.parse_args()
    checked = {os.path.realpath(f) for f in a.logs}
    earlier = [f for f in sorted(glob.glob(a.known)) if os.path.realpath(f) not in checked]

    old404, oldcalls = set(), set()
    for _, r in records(earlier):
        if r['response']['status'] == 404:
            old404.add(r['path'])
        if endpoint(r):
            oldcalls.add(endpoint(r))

    errors, new404, known404 = [], collections.OrderedDict(), set()
    generic, calls, total = collections.Counter(), collections.Counter(), 0
    for where, r in records(a.logs, a.start):
        if r.get('note') == 'no route' and not r['path'].startswith('/api/'):
            continue  # a browser or a port scan, not the game
        total += 1
        ep, status = endpoint(r), r['response']['status']
        code = (r['response'].get('headers') or {}).get('X-Error-Code', '0')
        if ep:
            calls[ep] += 1
        if status == 404 and r['path'].startswith('/AssetBundles/'):
            if r['path'] in old404:
                known404.add(r['path'])
            else:
                new404.setdefault(r['path'], (where, r['ts'], r.get('note', '')))
        elif code != '0' or status >= 400 or r.get('handler') in ('unknown', 'auth', 'strict') or \
                (r.get('decoded') and not r['decoded'].get('ok')):
            data = ((r.get('decoded') or {}).get('data')) or {}
            args = {k: v for k, v in data.items() if k not in COMMON} if isinstance(data, dict) else data
            errors.append(f"{where} {r['ts'][11:19]} {r['path']} status {status} code {code} "
                          f"{r.get('note', '')} {json.dumps(args, ensure_ascii=False)[:200]}")
        if ep and r.get('handler') == 'generic' and not ep.endswith('Fetch') and ep not in HARMLESS:
            generic[ep] += 1

    known = set(json.load(open(os.path.join(P, 'internal/gamedata/endpoints.json'))))
    print(f'{total} requests, {len(calls)} endpoints; compared with {len(earlier)} earlier log(s)')
    print(f'\nERRORS: {len(errors)}')
    for e in errors:
        print('  ' + e)
    print(f'\nNEW 404 BUNDLES: {len(new404)} (and {len(known404)} known ones)')
    for path, (where, ts, note) in new404.items():
        print(f'  {where} {ts[11:19]} {path[len("/AssetBundles/DmmAndroid/"):]} {note}')
    print('\nGENERIC ANSWERS TO CHANGES: ' + (', '.join(f'{e} x{n}' for e, n in generic.most_common()) or 'none'))
    print('\nCALLED FOR THE FIRST TIME: ' + (', '.join(sorted(set(calls) - oldcalls)) or 'none'))
    never = sorted(known - set(calls) - oldcalls)
    print(f'\nNEVER CALLED YET ({len(never)}): ' + ', '.join(never))
    return 1 if errors or new404 else 0


if __name__ == '__main__':
    sys.exit(main())
