"""Inventory of cached asset bundles (Unity cache) -> name, Hash128, CDN path.
Usage: python3 asset_inventory.py <.../files/UnityCache/Shared> <out.json>
Unity cache layout: <bundleName>/<hash128>/__data (+ __info)."""
import json, os, sys
sys.path.insert(0, os.path.dirname(__file__))
from apicodec import asset_bundle_file_path
root, out = sys.argv[1], sys.argv[2]
items = []
for dp, dns, fns in os.walk(root):
    if '__data' in fns:
        rel = os.path.relpath(dp, root).replace(os.sep, '/')
        name, h = rel.rsplit('/', 1)
        items.append({'name': name, 'hash128': h, 'size': os.path.getsize(os.path.join(dp, '__data')),
                      'cdn_path': asset_bundle_file_path(name)})
items.sort(key=lambda x: (x['name'], x['hash128']))
json.dump(items, open(out, 'w'), indent=0)
multi = {}
for it in items: multi.setdefault(it['name'], []).append(it['hash128'])
print(f"{len(items)} cached bundle versions, {len(multi)} unique bundles, "
      f"{sum(1 for v in multi.values() if len(v) > 1)} with >1 version, {sum(i['size'] for i in items)/1e9:.2f} GB")
