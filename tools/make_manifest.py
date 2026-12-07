"""Build the `DmmAndroid` AssetBundleManifest bundle that the client loads first.

    PYTHONPATH=.pydeps python3 tools/make_manifest.py [--out build/assetbundles/DmmAndroid] [--nibble-swap]

The real one was never cached on the device, so it is rebuilt from what we have:
  - bundle names + Hash128 + direct dependencies: notes/bundle_deps.json (tools/bundle_deps.py),
    plus build/rebuilt/bundles.json (tools/rebuild_ui.py: UI bundles the device never cached)
  - container: a small cached bundle used as a template (UnityFS 2021.1.28f1, SerializedFile v22,
    type trees on). Its TextAsset object becomes the AssetBundleManifest (class 290, type tree from
    UnityPy's TPK for 2021.1.28f1, path id 2); its AssetBundle object (path id 1) gets
    m_Container = [("assetbundlemanifest", manifest)] so LoadAsset<AssetBundleManifest>("AssetBundleManifest")
    finds it. The serialized file is renamed to CAB-md5("dmmandroid") so it can't clash with the template.

Hash128: the cache folder name is Hash128.ToString(); by default its hex digits are taken as bytes[0..15]
in order. If the client later asks for ?param=<hash> with each byte's nibbles swapped relative to
notes/bundle_deps.json, rebuild with --nibble-swap.
"""
import argparse
import hashlib
import json
import os
import sys

import UnityPy
from UnityPy.enums import ClassIDType
from UnityPy.helpers import Tpk
from UnityPy.helpers.UnityVersion import UnityVersion

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TEMPLATE = ("adventure/eventdata/eventdata0009203.evsc.assetbundle", "1df521b6afdac59f43c795e7473877d7")
MANIFEST_PATH_ID = 2


def hash_bytes(h: str, nibble_swap: bool) -> bytes:
    b = bytes.fromhex(h)
    if nibble_swap:
        b = bytes(((x & 0xF) << 4) | (x >> 4) for x in b)
    return b


def build_manifest_tree(deps: dict, nibble_swap: bool):
    names = sorted(set(deps) | {d for v in deps.values() for d in v["deps"]})
    index = {n: i for i, n in enumerate(names)}
    infos = []
    for n in names:
        v = deps.get(n)
        hb = hash_bytes(v["hash128"], nibble_swap) if v else bytes(16)
        infos.append((index[n], {
            "AssetBundleHash": {f"bytes[{i}]": hb[i] for i in range(16)},
            "AssetBundleDependencies": [index[d] for d in (v["deps"] if v else [])],
        }))
    tree = {
        "m_Name": "AssetBundleManifest",
        "AssetBundleNames": [(index[n], n) for n in names],
        "AssetBundlesWithVariant": [],
        "AssetBundleInfos": infos,
    }
    return tree, names


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--deps", default=os.path.join(REPO, "notes", "bundle_deps.json"))
    ap.add_argument("--rebuilt", default=os.path.join(REPO, "build", "rebuilt", "bundles.json"),
                    help="rebuilt bundles (tools/rebuild_ui.py), merged over --deps if the file exists")
    ap.add_argument("--out", default=os.path.join(REPO, "build", "assetbundles", "DmmAndroid"))
    ap.add_argument("--name", default="DmmAndroid")
    ap.add_argument("--nibble-swap", action="store_true")
    a = ap.parse_args()

    deps = json.load(open(a.deps))
    if os.path.exists(a.rebuilt):
        extra = json.load(open(a.rebuilt))
        deps.update(extra)
        print(f"{len(extra)} rebuilt bundles from {a.rebuilt}")
    tree, names = build_manifest_tree(deps, a.nibble_swap)

    tpath = os.path.join(REPO, "raw", "UnityCache", "Shared", TEMPLATE[0], TEMPLATE[1], "__data")
    env = UnityPy.load(tpath)
    bf = env.file
    (old_cab, sf), = [(k, v) for k, v in bf.files.items() if hasattr(v, "objects")]
    version = UnityVersion.from_str(sf.unity_version)
    ab = next(o for o in sf.objects.values() if o.class_id == ClassIDType.AssetBundle)
    ta = next(o for o in sf.objects.values() if o.class_id == ClassIDType.TextAsset)

    # TextAsset type -> AssetBundleManifest type (the object keeps its type index).
    st = ta.serialized_type
    st.class_id = int(ClassIDType.AssetBundleManifest)
    st.node = Tpk.get_typetree_node(st.class_id, version)
    for i, n in enumerate(st.node.traverse()):  # TPK nodes leave these unset; the blob needs ints
        n.m_TypeFlags = n.m_TypeFlags or 0
        n.m_RefTypeHash = n.m_RefTypeHash or 0
        n.m_MetaFlag = n.m_MetaFlag or 0
        n.m_VariableCount = n.m_VariableCount or 0
        n.m_Index = i
    st.old_type_hash = bytes(16)
    st.type_dependencies = ()
    ta.class_id = st.class_id
    ta.type = ClassIDType.AssetBundleManifest
    ta.path_id = MANIFEST_PATH_ID
    ta.save_typetree(tree, st.node)

    abt = ab.read_typetree()
    pptr = {"m_FileID": 0, "m_PathID": MANIFEST_PATH_ID}
    abt.update({
        "m_Name": "",
        "m_PreloadTable": [pptr],
        "m_Container": [("assetbundlemanifest", {"preloadIndex": 0, "preloadSize": 1, "asset": pptr})],
        "m_MainAsset": {"preloadIndex": 0, "preloadSize": 0, "asset": {"m_FileID": 0, "m_PathID": 0}},
        "m_AssetBundleName": "",
        "m_Dependencies": [],
        "m_IsStreamedSceneAssetBundle": False,
        "m_SceneHashes": [],
    })
    ab.save_typetree(abt)

    sf.objects = {o.path_id: o for o in (ab, ta)}
    new_cab = "CAB-" + hashlib.md5(a.name.lower().encode()).hexdigest()
    bf.files = {(new_cab if k == old_cab else k): v for k, v in bf.files.items()}
    sf.name = new_cab
    sf.mark_changed()

    data = bf.save(packer="original")  # same header/block flags as the template (LZ4HC, Unity 2021 layout)
    os.makedirs(os.path.dirname(a.out), exist_ok=True)
    with open(a.out, "wb") as f:
        f.write(data)

    # Read it back as a check.
    env2 = UnityPy.load(a.out)
    (cab2, sf2), = [(k, v) for k, v in env2.file.files.items() if hasattr(v, "objects")]
    got = {o.class_id: o for o in sf2.objects.values()}
    m = got[int(ClassIDType.AssetBundleManifest)].read_typetree(st.node)
    b = got[int(ClassIDType.AssetBundle)].read_typetree()
    assert len(m["AssetBundleNames"]) == len(names) == len(m["AssetBundleInfos"])
    assert b["m_Container"][0][0] == "assetbundlemanifest"
    sample = next(n for n in names if deps.get(n, {}).get("deps"))
    i = names.index(sample)
    info = dict(m["AssetBundleInfos"])[i]
    hb = bytes(info["AssetBundleHash"][f"bytes[{k}]"] for k in range(16))
    assert hb == hash_bytes(deps[sample]["hash128"], a.nibble_swap)
    print(f"wrote {a.out}: {len(data)} bytes, {cab2}, {len(names)} bundles "
          f"({sum(1 for n in names if n not in deps)} uncached deps), "
          f"e.g. {sample} -> {[names[j] for j in info['AssetBundleDependencies']]}")


if __name__ == "__main__":
    sys.exit(main())
