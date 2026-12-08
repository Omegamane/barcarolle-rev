"""Rebuild UI bundles the source device never cached, by cloning cached ones (Phase 7, approach A).

    PYTHONPATH=.pydeps python3 tools/rebuild_ui.py [names...]     # default: every recipe
    PYTHONPATH=.pydeps python3 tools/rebuild_ui.py --list

The client builds a screen by loading a prefab and finding its children **by name** (each View's
s_GameObjectNameArray; read them with `tools/dis.sh 'App.<View>$$.cctor'`). Most of what a screen shows
is added at run time (tab groups, list cells, buttons are separate cached UI parts), so a prefab with the
right names, the right layout components and a sensible layout is enough.

A recipe starts from a cached bundle with the same building blocks, keeps one prefab, renames, moves,
removes and swaps components, and writes the result as a new bundle:
  - build/rebuilt/<bundle name>/<hash128>/__data  (hash128 = md5 of the file)
  - build/rebuilt/bundles.json                     (same entries as notes/bundle_deps.json)
`tools/make_manifest.py` and the server (`-rebuilt`) merge bundles.json with notes/bundle_deps.json, so
rerun make_manifest.py and restart the server after a rebuild.

The serialized file gets a new CAB name (CAB-md5(bundle name)): Unity refuses to load two bundles with
the same CAB, and the template bundle may be loaded at the same time. MonoScripts are in-file in these
UI bundles, so MonoBehaviours keep working. Sprites from other bundles (FileID != 0) stay external; the
bundle keeps the template's dependency list.

One recipe is different: `common_menu_icons` patches the cached ui/common in place (same CAB, same .resS,
two container entries and one inline texture added) for the header menu entries of the client patch.

Rebuilt bundles are derived from the game's files: they stay in build/ (gitignored), never published.
"""
import argparse
import copy
import hashlib
import json
import os
import random
import sys

import UnityPy
from UnityPy.helpers.TypeTreeNode import TypeTreeNode

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
CACHE = os.path.join(REPO, "raw", "UnityCache", "Shared")
OUT = os.path.join(REPO, "build", "rebuilt")
DEPS = json.load(open(os.path.join(REPO, "notes", "bundle_deps.json")))
PREFAB_ROOT = "assets/app/assetbundledatas/"


def copy_node(n):
    """Deep copy of a TypeTreeNode (it can't be pickled, so copy.deepcopy fails)."""
    return TypeTreeNode(n.m_Level, n.m_Type, n.m_Name, n.m_ByteSize, n.m_Version,
                        [copy_node(c) for c in n.m_Children], n.m_TypeFlags, n.m_VariableCount, n.m_Index,
                        n.m_MetaFlag, n.m_RefTypeHash)


def pptrs(node, out, skip=("m_Father",)):
    """Collect every PPtr dict ({m_FileID, m_PathID}) in a type tree."""
    if isinstance(node, dict):
        if set(node) == {"m_FileID", "m_PathID"}:
            out.append(node)
            return
        for k, v in node.items():
            if k not in skip:
                pptrs(v, out, skip)
    elif isinstance(node, (list, tuple)):
        for v in node:
            pptrs(v, out, skip)


class Clone:
    """One cached bundle opened for editing."""

    def __init__(self, src):
        self.src = src
        h = DEPS[src]["hash128"]
        self.env = UnityPy.load(os.path.join(CACHE, src, h, "__data"))
        self.bf = self.env.file
        (self.cab, self.sf), = [(k, v) for k, v in self.bf.files.items() if hasattr(v, "objects")]
        self.obj = dict(self.sf.objects)
        self.trees = {}
        self.dirty = set()
        self.rng = random.Random(src)  # new path ids, stable across runs
        self.extra_deps = []

    # --- reading -------------------------------------------------------------------------------
    def t(self, pid):
        if pid not in self.trees:
            self.trees[pid] = self.obj[pid].read_typetree()
        return self.trees[pid]

    def kind(self, pid):
        return self.obj[pid].type.name

    def cls(self, pid):
        """Class name of a component (MonoBehaviour -> its script's class)."""
        if self.kind(pid) != "MonoBehaviour":
            return self.kind(pid)
        s = self.t(pid)["m_Script"]
        return self.t(s["m_PathID"])["m_ClassName"] if s["m_FileID"] == 0 else f"ext{s['m_FileID']}"

    def gos(self, name, under=None):
        hits = [p for p, o in self.obj.items() if o.type.name == "GameObject" and self.t(p)["m_Name"] == name]
        if under is not None:
            inside = set(self.subtree_gos(self.go(under)))
            hits = [p for p in hits if p in inside]
        return hits

    def go(self, name, under=None):
        if isinstance(name, int):
            return name
        hits = self.gos(name, under)
        if len(hits) != 1:
            raise KeyError(f"{self.src}: GameObject {name!r} (under {under!r}): {len(hits)} matches")
        return hits[0]

    def comps(self, go):
        return [c["component"]["m_PathID"] for c in self.t(go)["m_Component"]]

    def comp(self, go, cls):
        hits = [c for c in self.comps(go) if self.cls(c) == cls]
        if len(hits) != 1:
            raise KeyError(f"{self.t(go)['m_Name']}: component {cls}: {len(hits)} matches")
        return hits[0]

    def rt(self, go):
        return next(c for c in self.comps(go) if self.kind(c) in ("RectTransform", "Transform"))

    def children(self, go):
        return [self.t(ch["m_PathID"])["m_GameObject"]["m_PathID"] for ch in self.t(self.rt(go))["m_Children"]]

    def subtree_gos(self, go):
        out = [go]
        for ch in self.children(go):
            out += self.subtree_gos(ch)
        return out

    def dump(self, go, depth=0):
        print("  " * depth + self.t(go)["m_Name"], [self.cls(c) for c in self.comps(go) if self.kind(c) != "RectTransform"])
        for ch in self.children(go):
            self.dump(ch, depth + 1)

    # --- editing -------------------------------------------------------------------------------
    def edit(self, pid):
        self.dirty.add(pid)
        return self.t(pid)

    def rename(self, old, new, under=None):
        self.edit(self.go(old, under))["m_Name"] = new

    def remove(self, name, under=None):
        go = self.go(name, under)
        rt = self.rt(go)
        father = self.t(rt)["m_Father"]["m_PathID"]
        kids = self.edit(father)["m_Children"]
        kids[:] = [k for k in kids if k["m_PathID"] != rt]

    def reparent(self, name, parent, under=None):
        """Move GameObject `name` (keeping its children) to the end of `parent`'s children."""
        go, dst = self.go(name, under), self.go(parent, under)
        rt = self.rt(go)
        father = self.t(rt)["m_Father"]["m_PathID"]
        kids = self.edit(father)["m_Children"]
        kids[:] = [k for k in kids if k["m_PathID"] != rt]
        self.edit(rt)["m_Father"] = {"m_FileID": 0, "m_PathID": self.rt(dst)}
        self.edit(self.rt(dst))["m_Children"].append({"m_FileID": 0, "m_PathID": rt})

    def rect(self, name, under=None, **kw):
        """Set RectTransform fields: pos=(x, y), size=(w, h), anchor_min, anchor_max, pivot."""
        d = self.edit(self.rt(self.go(name, under)))
        keys = {"pos": "m_AnchoredPosition", "size": "m_SizeDelta", "anchor_min": "m_AnchorMin",
                "anchor_max": "m_AnchorMax", "pivot": "m_Pivot"}
        for k, v in kw.items():
            d[keys[k]] = {"x": float(v[0]), "y": float(v[1])}

    def set(self, go_name, cls, under=None, **fields):
        d = self.edit(self.comp(self.go(go_name, under), cls))
        for k, v in fields.items():
            d[k] = v

    def move_component(self, src_comp, dst_go, replace_cls=None):
        """Attach an existing component object (e.g. a GridLayoutGroup from another prefab in the
        same file) to dst_go, dropping dst_go's component of class replace_cls."""
        comps = self.edit(dst_go)["m_Component"]
        if replace_cls:
            old = self.comp(dst_go, replace_cls)
            comps[:] = [c for c in comps if c["component"]["m_PathID"] != old]
        comps.append({"component": {"m_FileID": 0, "m_PathID": src_comp}})
        self.edit(src_comp)["m_GameObject"] = {"m_FileID": 0, "m_PathID": dst_go}

    # --- adding objects ------------------------------------------------------------------------
    def new_pid(self):
        while True:
            p = self.rng.randrange(-2**63, 2**63)
            if p not in self.obj and p != 0:
                return p

    def _add(self, like, tree, type_id=None):
        """New object: a copy of object `like`'s reader (same class) holding `tree`."""
        o = copy.copy(self.obj[like])
        o.path_id = self.new_pid()
        if type_id is not None:
            o.type_id = type_id
            o.serialized_type = self.sf.types[type_id]
        self.obj[o.path_id] = o
        self.trees[o.path_id] = tree
        self.dirty.add(o.path_id)
        return o.path_id

    def clone(self, name, parent, new_name=None, under=None, index=None):
        """Copy GameObject `name` with its children and components under GameObject `parent`
        (pids or names); references inside the copied subtree point at the copies."""
        src = name if isinstance(name, int) else self.go(name, under)
        dst = parent if isinstance(parent, int) else self.go(parent, under)
        olds = []
        for g in self.subtree_gos(src):
            olds += [g] + self.comps(g)
        new = {}
        for p in olds:
            new[p] = self._add(p, copy.deepcopy(self.t(p)))
        for p in new.values():
            refs = []
            pptrs(self.t(p), refs, skip=())
            for r in refs:
                if r["m_FileID"] == 0 and r["m_PathID"] in new:
                    r["m_PathID"] = new[r["m_PathID"]]
        root, rt = new[src], new[self.rt(src)]
        self.t(rt)["m_Father"] = {"m_FileID": 0, "m_PathID": self.rt(dst)}
        kids = self.edit(self.rt(dst))["m_Children"]
        kids.insert(len(kids) if index is None else index, {"m_FileID": 0, "m_PathID": rt})
        if new_name:
            self.t(root)["m_Name"] = new_name
        return root

    def add_script(self, class_name, namespace, assembly, node):
        """A MonoScript plus a MonoBehaviour type for it; returns (script pid, type index).
        `node` is the type tree. Unity reads MonoBehaviours of bundles with type trees field by
        field by name, so fields left out keep their C# defaults."""
        ms_like = next(p for p in self.obj if self.kind(p) == "MonoScript")
        props = hashlib.md5(repr([(n.m_Type, n.m_Name) for n in node.traverse()]).encode()).digest()
        ms = self._add(ms_like, {
            "m_Name": class_name, "m_ExecutionOrder": 0,
            "m_PropertiesHash": {f"bytes[{i}]": props[i] for i in range(16)},
            "m_ClassName": class_name, "m_Namespace": namespace, "m_AssemblyName": assembly})
        si = copy.copy(self.sf.script_types[0])
        si.local_serialized_file_index, si.local_identifier_in_file = 0, ms
        self.sf.script_types.append(si)
        mb_type = next(t for t in self.sf.types if t.class_id == 114)
        t = copy.copy(mb_type)
        t.script_type_index = len(self.sf.script_types) - 1
        t.script_id = hashlib.md5(f"{assembly}:{namespace}.{class_name}".encode()).digest()
        t.old_type_hash = props
        t.type_dependencies = ()
        t.node = node
        self.sf.types.append(t)
        return ms, len(self.sf.types) - 1

    def add_mono(self, go, type_id, tree):
        """Attach a new MonoBehaviour of type `type_id` (from add_script) to GameObject `go`."""
        like = next(p for p in self.obj if self.kind(p) == "MonoBehaviour")
        tree = dict(tree, m_GameObject={"m_FileID": 0, "m_PathID": go})
        mb = self._add(like, tree, type_id)
        self.edit(go)["m_Component"].append({"component": {"m_FileID": 0, "m_PathID": mb}})
        return mb

    def add_external(self, bundle):
        """FileID for objects of another bundle (added to the externals and the dependencies)."""
        cab = DEPS[bundle]["cab"]
        for i, e in enumerate(self.sf.externals):
            if cab in e.path:
                return i + 1
        e = copy.copy(self.sf.externals[0])
        e.path = f"archive:/{cab}/{cab}"
        self.sf.externals.append(e)
        self.extra_deps.append(bundle)
        return len(self.sf.externals)

    def type_node(self, cls):
        """The type tree of an in-file MonoBehaviour class."""
        p = next(p for p in self.obj if self.kind(p) == "MonoBehaviour" and self.cls(p) == cls)
        return self.obj[p].serialized_type.node, p

    def input_field_type(self):
        """GameFrame.UIInputField (: UnityEngine.UI.InputField : Selectable), which no cached bundle
        has. Type tree = UIButton's MonoBehaviour header and Selectable fields, then InputField's
        serialized fields (names and types from dump.cs; m_AsteriskChar and the three events are
        left out and keep their defaults). Returns (script pid, type index, a UIButton's values)."""
        button, bp = self.type_node("UIButton")
        kids = button.m_Children
        cut = [n.m_Name for n in kids].index("m_TargetGraphic") + 1
        by = {n.m_Name: n for n in kids}
        colors = {n.m_Name: n for n in by["m_Colors"].m_Children}

        def like(src, name, typ=None, meta=None):
            return TypeTreeNode(src.m_Level, typ or src.m_Type, name, src.m_ByteSize, src.m_Version,
                                [copy_node(c) for c in src.m_Children], src.m_TypeFlags, src.m_VariableCount, 0,
                                src.m_MetaFlag if meta is None else meta, src.m_RefTypeHash)
        i, b, f = by["m_Transition"], by["m_Interactable"], colors["m_ColorMultiplier"]
        col = colors["m_NormalColor"]
        fields = [
            like(by["m_TargetGraphic"], "m_TextComponent", "PPtr<$Text>"),
            like(by["m_TargetGraphic"], "m_Placeholder"),
            like(i, "m_ContentType"), like(i, "m_InputType"), like(i, "m_KeyboardType"), like(i, "m_LineType"),
            like(b, "m_HideMobileInput"), like(i, "m_CharacterValidation"), like(i, "m_CharacterLimit"),
            like(col, "m_CaretColor", meta=0), like(b, "m_CustomCaretColor"), like(col, "m_SelectionColor", meta=0),
            like(by["m_Name"], "m_Text", meta=0x8000), like(f, "m_CaretBlinkRate"), like(i, "m_CaretWidth"),
            like(b, "m_ReadOnly"), like(b, "m_ShouldActivateOnSelect"),
        ]
        for n in fields:
            delta = 1 - n.m_Level
            for c in n.traverse():
                c.m_Level += delta
        root = TypeTreeNode(button.m_Level, button.m_Type, button.m_Name, button.m_ByteSize, button.m_Version,
                            [copy_node(k) for k in kids[:cut]] + fields, button.m_TypeFlags, button.m_VariableCount, 0,
                            button.m_MetaFlag, button.m_RefTypeHash)
        for idx, n in enumerate(root.traverse()):
            n.m_Index = idx
        ms, tid = self.add_script("UIInputField", "GameFrame", "Assembly-CSharp.dll", root)
        return ms, tid, self.t(bp)

    def clone_root(self, src, new_name):
        """A second prefab root: a copy of root GameObject `src` with its subtree, detached."""
        g = self.clone(src, src, new_name)
        rt = self.rt(g)
        kids = self.edit(self.rt(self.go(src)))["m_Children"]
        kids[:] = [k for k in kids if k["m_PathID"] != rt]
        self.t(rt)["m_Father"] = {"m_FileID": 0, "m_PathID": 0}
        return g

    def externalize(self, roots, kinds=("Sprite", "Texture2D", "Font", "Material")):
        """Point the prefabs' references to in-file sprites, textures, fonts and materials at the
        template bundle itself (a dependency), so no texture is copied. For templates that hold their
        own art, such as global.assetbundle."""
        fid = self.add_external(self.src)
        for root in roots:
            for p in self.reach(self.go(root)):
                if self.kind(p) in kinds:
                    continue
                refs = []
                pptrs(self.t(p), refs, skip=())
                hit = [r for r in refs if r["m_FileID"] == 0 and r["m_PathID"] in self.obj
                       and self.kind(r["m_PathID"]) in kinds]
                if hit:
                    self.edit(p)
                    for r in hit:
                        r["m_FileID"] = fid

    def add_copy(self, go, like, **fields):
        """Attach to GameObject `go` a copy of component `like` (same file), with `fields` changed."""
        tree = copy.deepcopy(self.t(like))
        tree.update(fields, m_GameObject={"m_FileID": 0, "m_PathID": self.go(go)})
        c = self._add(like, tree)
        self.edit(self.go(go))["m_Component"].append({"component": {"m_FileID": 0, "m_PathID": c}})
        return c

    def add_builtin(self, go, class_name, namespace, assembly, **int_fields):
        """Attach a UnityEngine component this file has no type for whose fields are all ints/enums
        (e.g. ContentSizeFitter: m_HorizontalFit, m_VerticalFit). Type tree = an in-file layout
        group's MonoBehaviour header plus one int node per field."""
        key = ("builtin", class_name)
        if key not in self.__dict__:
            node, _ = self.type_node("VerticalLayoutGroup")
            kids = node.m_Children
            head = kids[:[n.m_Name for n in kids].index("m_Name") + 1]
            like = next(n for n in kids if n.m_Name == "m_ChildAlignment")
            fields = []
            for name in int_fields:
                n = copy_node(like)
                n.m_Name = name
                fields.append(n)
            root = TypeTreeNode(node.m_Level, node.m_Type, node.m_Name, node.m_ByteSize, node.m_Version,
                                [copy_node(k) for k in head] + fields, node.m_TypeFlags, node.m_VariableCount, 0,
                                node.m_MetaFlag, node.m_RefTypeHash)
            for idx, n in enumerate(root.traverse()):
                n.m_Index = idx
            self.__dict__[key] = self.add_script(class_name, namespace, assembly, root)
        ms, tid = self.__dict__[key]
        return self.add_mono(self.go(go), tid, dict(
            {"m_Enabled": 1, "m_Script": {"m_FileID": 0, "m_PathID": ms}, "m_Name": ""}, **int_fields))

    def import_object(self, bundle, pid, **fields):
        """Copy object `pid` of another cached bundle (e.g. a Sprite) into this file, adding its type
        if this file has none. Its references go out to that bundle (FileID 0) or to that bundle's
        own dependencies, so nothing else is copied (a sprite keeps its texture where it is)."""
        other = Clone(bundle)
        src = other.obj[pid]
        st = src.serialized_type
        tid = next((i for i, t in enumerate(self.sf.types) if t.class_id == st.class_id and t.script_type_index < 0
                    and t.node is not None and [n.m_Name for n in t.node.m_Children] == [n.m_Name for n in st.node.m_Children]), None)
        if tid is None:
            t = copy.copy(st)
            t.type_dependencies = ()
            self.sf.types.append(t)
            tid = len(self.sf.types) - 1
        cabs = {v["cab"]: k for k, v in DEPS.items()}
        tree = copy.deepcopy(other.t(pid))
        refs = []
        pptrs(tree, refs, skip=())
        for r in refs:
            if r["m_PathID"] == 0:
                continue
            dep = bundle if r["m_FileID"] == 0 else cabs[other.sf.externals[r["m_FileID"] - 1].path.split("/")[-1]]
            r["m_FileID"] = self.add_external(dep)
        tree.update(fields)
        o = copy.copy(src)
        o.assets_file = self.sf
        o.path_id = self.new_pid()
        o.type_id, o.serialized_type = tid, self.sf.types[tid]
        self.obj[o.path_id] = o
        self.trees[o.path_id] = tree
        self.dirty.add(o.path_id)
        return o.path_id

    def add_toggle_group(self, go, toggles, on, allow_switch_off=0):
        """Give GameObject `go` a UnityEngine.UI.ToggleGroup and join the UIToggle GameObjects `toggles`
        to it, `on` being the one switched on in the prefab. For templates without a ToggleGroup type:
        its type tree is a MonoBehaviour header (from the UIToggle type) plus m_AllowSwitchOff."""
        node, tp = self.type_node("UIToggle")
        kids = node.m_Children
        head = kids[:[n.m_Name for n in kids].index("m_Name") + 1]
        flag = next(n for n in kids if n.m_Name == "m_IsOn")
        allow = copy_node(flag)
        allow.m_Name = "m_AllowSwitchOff"
        root = TypeTreeNode(node.m_Level, node.m_Type, node.m_Name, node.m_ByteSize, node.m_Version,
                            [copy_node(k) for k in head] + [allow], node.m_TypeFlags, node.m_VariableCount, 0,
                            node.m_MetaFlag, node.m_RefTypeHash)
        for idx, n in enumerate(root.traverse()):
            n.m_Index = idx
        ms, tid = self.add_script("ToggleGroup", "UnityEngine.UI", "UnityEngine.UI.dll", root)
        group = self.add_mono(self.go(go), tid, {
            "m_Enabled": 1, "m_Script": {"m_FileID": 0, "m_PathID": ms}, "m_Name": "",
            "m_AllowSwitchOff": allow_switch_off})
        for t in toggles:
            d = self.edit(self.comp(self.go(t), "UIToggle"))
            d["m_Group"] = {"m_FileID": 0, "m_PathID": group}
            d["m_IsOn"] = int(t == on)
        return group

    def add_input_field(self, go, text_go, placeholder_go, limit, line_type=0):
        """Make GameObject `go` (with an Image) an UIInputField showing UIText children."""
        if not hasattr(self, "_input_type"):
            self._input_type = self.input_field_type()
        ms, tid, btn = self._input_type
        pp = lambda p: {"m_FileID": 0, "m_PathID": p}
        image = self.comp(go, "Image")
        tree = {
            "m_Enabled": 1, "m_Script": pp(ms), "m_Name": "",
            "m_Navigation": copy.deepcopy(btn["m_Navigation"]), "m_Transition": 0,
            "m_Colors": copy.deepcopy(btn["m_Colors"]), "m_SpriteState": copy.deepcopy(btn["m_SpriteState"]),
            "m_AnimationTriggers": copy.deepcopy(btn["m_AnimationTriggers"]), "m_Interactable": 1,
            "m_TargetGraphic": pp(image),
            "m_TextComponent": pp(self.comp(text_go, "UIText")),
            "m_Placeholder": pp(self.comp(placeholder_go, "UIText")),
            "m_ContentType": 0, "m_InputType": 0, "m_KeyboardType": 0, "m_LineType": line_type,
            "m_HideMobileInput": 0, "m_CharacterValidation": 0, "m_CharacterLimit": limit,
            "m_CaretColor": {"r": 0.196, "g": 0.196, "b": 0.196, "a": 1.0}, "m_CustomCaretColor": 0,
            "m_SelectionColor": {"r": 0.659, "g": 0.808, "b": 1.0, "a": 0.753},
            "m_Text": "", "m_CaretBlinkRate": 0.85, "m_CaretWidth": 1, "m_ReadOnly": 0,
            "m_ShouldActivateOnSelect": 1,
        }
        self.edit(image)["m_RaycastTarget"] = 1
        return self.add_mono(go, tid, tree)

    # --- writing -------------------------------------------------------------------------------
    def reach(self, root_go):
        """In-file objects a prefab uses: its GameObjects, their components, and what those point
        at (MonoScripts, in-file sprites...). m_Father is not followed (it points up)."""
        seen, todo = set(), [root_go]
        while todo:
            p = todo.pop()
            if p in seen or p == 0:
                continue
            seen.add(p)
            refs = []
            pptrs(self.t(p), refs)
            for r in refs:
                if r["m_FileID"] == 0 and r["m_PathID"] in self.obj:
                    todo.append(r["m_PathID"])
        return seen

    def save(self, name, assets):
        """assets: [(container path under assets/app/assetbundledatas/, root GameObject name)].
        A root may also be the pid of another in-file asset, such as a Sprite (path ending .png)."""
        ab = next(p for p in self.obj if self.kind(p) == "AssetBundle")
        keep, container, preload = {ab}, [], []
        for path, root in assets:
            go = self.go(root)
            if self.kind(go) == "GameObject" and self.t(self.rt(go))["m_Father"]["m_PathID"] != 0:
                raise ValueError(f"{root} is not a prefab root")
            used = self.reach(go)
            keep |= used
            ext = []
            for p in sorted(used):
                refs = []
                pptrs(self.t(p), refs)
                ext += [(r["m_FileID"], r["m_PathID"]) for r in refs if r["m_FileID"] != 0]
            start = len(preload)
            preload += [{"m_FileID": 0, "m_PathID": p} for p in sorted(used)]
            preload += [{"m_FileID": f, "m_PathID": p} for f, p in dict.fromkeys(ext)]
            container.append((PREFAB_ROOT + path, {"preloadIndex": start, "preloadSize": len(preload) - start,
                                                   "asset": {"m_FileID": 0, "m_PathID": go}}))
        return self._write(name, ab, keep, preload, container)

    def save_assets(self, name, assets):
        """Like save, for plain assets: [(path under assets/app/assetbundledatas/, [pids])]. Every pid
        is listed under its path (a Sprite with its Texture2D, as cached sprite bundles do; a TextAsset).
        Kept textures must hold their pixels inline (m_StreamData empty): the template's .resS is dropped."""
        ab = next(p for p in self.obj if self.kind(p) == "AssetBundle")
        keep, container, preload = {ab}, [], []
        for path, pids in assets:
            used = set()
            for p in pids:
                used |= self.reach(p)
            keep |= used
            start = len(preload)
            preload += [{"m_FileID": 0, "m_PathID": p} for p in sorted(used)]
            container += [(PREFAB_ROOT + path, {"preloadIndex": start, "preloadSize": len(used),
                                                "asset": {"m_FileID": 0, "m_PathID": p}}) for p in pids]
        return self._write(name, ab, keep, preload, container)

    def _write(self, name, ab, keep, preload, container):
        d = self.edit(ab)
        d.update({"m_Name": name, "m_AssetBundleName": name, "m_PreloadTable": preload,
                  "m_Container": sorted(container, key=lambda c: c[0])})
        # Nothing kept may point at a dropped object.
        for p in keep:
            refs = []
            pptrs(self.t(p), refs, skip=())
            bad = [r for r in refs if r["m_FileID"] == 0 and r["m_PathID"] not in keep and r["m_PathID"] != 0]
            for r in bad:
                if self.kind(p) in ("RectTransform", "Transform"):
                    continue  # m_Father of a kept root, checked above
                raise ValueError(f"{self.kind(p)} {p} points at dropped object {r['m_PathID']}")
        for p in self.dirty & keep:
            self.obj[p].save_typetree(self.trees[p])
        self.sf.objects = {p: o for p, o in self.obj.items() if p in keep}
        # Drop types and script entries nothing kept uses (dropped prefabs' MonoScripts).
        used_types = sorted({o.type_id for o in self.sf.objects.values()})
        tmap = {old: new for new, old in enumerate(used_types)}
        types = [self.sf.types[i] for i in used_types]
        used_scripts = sorted({t.script_type_index for t in types if t.script_type_index >= 0})
        smap = {old: new for new, old in enumerate(used_scripts)}
        scripts = [self.sf.script_types[i] for i in used_scripts]
        for i in used_scripts:
            assert self.sf.script_types[i].local_identifier_in_file in keep, "script of a kept type dropped"
        for t in types:
            if t.script_type_index >= 0:
                t.script_type_index = smap[t.script_type_index]
        for o in self.sf.objects.values():
            o.type_id = tmap[o.type_id]
        self.sf.types, self.sf.script_types = types, scripts
        new_cab = "CAB-" + hashlib.md5(name.encode()).hexdigest()
        for p in keep:
            if self.kind(p) == "Texture2D" and self.t(p)["m_StreamData"]["size"]:
                raise NotImplementedError("streamed textures: rename the .resS and its m_StreamData paths")
        self.bf.files = {new_cab: self.sf}  # no .resS: kept textures (if any) are inline
        self.sf.name = new_cab
        self.sf.mark_changed()
        data = self.bf.save(packer="original")
        h = hashlib.md5(data).hexdigest()
        out = os.path.join(OUT, name, h)
        os.makedirs(out, exist_ok=True)
        with open(os.path.join(out, "__data"), "wb") as f:
            f.write(data)
        check(name, h, [k for k, _ in container])
        print(f"{name}: {h}, {len(data)} bytes, {len(keep)} objects, from {self.src}")
        return {"bundle_name": name, "cab": new_cab, "deps": DEPS[self.src]["deps"] + self.extra_deps, "hash128": h,
                "rebuilt_from": self.src}


    def save_patched(self, name, add):
        """Write this bundle back under its own name and CAB (so other bundles' references still
        resolve, and its .resS stays), with container entries added: add = [(path under
        assets/app/assetbundledatas/, [asset pids])]. For a patched copy of a cached bundle; the
        manifest and the server then serve it instead of the cached one."""
        ab = next(p for p in self.obj if self.kind(p) == "AssetBundle")
        d = self.edit(ab)
        for path, pids in add:
            key = PREFAB_ROOT + path
            if any(k == key for k, _ in d["m_Container"]):
                raise ValueError(f"{key} already in {name}")
            start = len(d["m_PreloadTable"])
            d["m_PreloadTable"] += [{"m_FileID": 0, "m_PathID": p} for p in pids]
            for p in pids:
                d["m_Container"].append((key, {"preloadIndex": start, "preloadSize": len(pids),
                                               "asset": {"m_FileID": 0, "m_PathID": p}}))
        d["m_Container"].sort(key=lambda c: c[0])  # a multimap: sorted by key, stable
        for p in self.dirty:
            self.obj[p].save_typetree(self.trees[p])
        self.sf.objects = dict(self.obj)
        self.sf.mark_changed()
        data = self.bf.save(packer="original")
        h = hashlib.md5(data).hexdigest()
        out = os.path.join(OUT, name, h)
        os.makedirs(out, exist_ok=True)
        with open(os.path.join(out, "__data"), "wb") as f:
            f.write(data)
        env = UnityPy.load(os.path.join(out, "__data"))
        keys = {k for k, _ in next(o for o in env.objects if o.type.name == "AssetBundle").read_typetree()["m_Container"]}
        assert all(PREFAB_ROOT + p in keys for p, _ in add)
        print(f"{name}: {h}, {len(data)} bytes, {len(add)} container entries added (patched in place)")
        return {"bundle_name": name, "cab": self.cab, "deps": DEPS[self.src]["deps"], "hash128": h,
                "rebuilt_from": self.src}


def check(name, h, paths):
    """Read the written bundle back: container paths, and every prefab's tree resolves."""
    env = UnityPy.load(os.path.join(OUT, name, h, "__data"))
    objs = {o.path_id: o for o in env.objects}
    ab = next(o for o in env.objects if o.type.name == "AssetBundle").read_typetree()
    assert [k for k, _ in ab["m_Container"]] == sorted(paths), ab["m_Container"]
    for o in env.objects:
        o.read_typetree()
    for _, v in ab["m_Container"]:
        assert objs[v["asset"]["m_PathID"]].type.name in ("GameObject", "Sprite", "Texture2D", "TextAsset")


# --- recipes -------------------------------------------------------------------------------------
# Each recipe returns the bundles.json entry. Names a View looks up are in comments.

def item_top():
    """ui/item/top: ItemMainView (menu -> アイテム). Looks up ItemScrollView (UIScrollObjectSelect,
    added if missing), ItemTabNode (UIListTabGroupView loads its own part under it) and ContentViewNode
    (UIRewardCardInfoView cells, laid out by the content's layout group: initContentInfo gets 0 sizes).
    Template: the present screen (same tab node + scroll list frame), without its NPC, receive-all
    button and "no item" text; the list widened to the whole screen and given the grid of the
    owned-materials list (110x134 cards, the same UIRewardCardInfoView cells)."""
    c = Clone("ui/present.assetbundle")
    root = "PresentMainView"
    for n in ("NpcCharacterViewNode", "ButtonBaseImage", "NoItemText"):
        c.remove(n, under=root)
    c.rename(root, "ItemMainView")
    root = "ItemMainView"
    c.rename("PresentTabNode", "ItemTabNode", under=root)
    c.rename("PresentScrollView", "ItemScrollView", under=root)
    c.rename("PresentListViewNode", "ItemListViewNode", under=root)
    c.rename("PresetListView", "ItemListView", under=root)
    w, h = 1040, 498
    c.rect("ItemListViewNode", under=root, pos=(0, -55), size=(w, h))
    for n in ("ItemListView", "BackgroundImage", "ItemScrollView"):
        c.rect(n, under=root, size=(w, h))
    c.rect("ItemTabNode", under=root, pos=(-w / 2 + 150, 214))
    # Grid from the receive-all popup's ContentViewNode (same file), sized like the materials list.
    grid = c.comp(c.go("ContentViewNode", under="PresentRecieveAllPopupContentView"), "GridLayoutGroup")
    content = c.go("ContentViewNode", under=root)
    c.move_component(grid, content, replace_cls="VerticalLayoutGroup")
    cols = 8  # viewport = w - 30; 17 + 8*110 + 7*14 = 995
    c.edit(grid).update({"m_Padding": {"m_Left": 17, "m_Right": 0, "m_Top": 20, "m_Bottom": 20},
                         "m_CellSize": {"x": 110.0, "y": 134.0}, "m_Spacing": {"x": 14.0, "y": 16.0},
                         "m_Constraint": 1, "m_ConstraintCount": cols})
    return c.save("ui/item/top.assetbundle", [("ui/item/top/itemmainview.prefab", root)])


def input_popup(bundle, path, root, field, hint, placeholder, limit, multi_line=False):
    """A text-input popup content (the popup frame, title and OK/cancel buttons come from the
    common popup base). The View looks up one UIInputField by name (s_InputFieldGameObjectNameArray)
    and only sets/reads its text, so the prefab's m_CharacterLimit is the only length limit (the
    client checks nothing else; limits are guesses). Template: the present screen's receive-all
    popup content (LayoutElement root, grey message text, framed box), its scroll list removed;
    the box becomes the input field, with two copies of the message text as Text and Placeholder.
    No cached bundle has an input field: add_input_field adds the UIInputField type."""
    c = Clone("ui/present.assetbundle")
    c.rename("PresentRecieveAllPopupContentView", root)
    c.remove("ScrollView", under=root)
    c.rename("ScrollBaseImage", field, under=root)
    box_h = 170 if multi_line else 64
    root_h = 200 + box_h
    c.rect(root, size=(646, root_h))
    c.set(root, "LayoutElement", m_MinWidth=646.0, m_MinHeight=float(root_h))
    c.rect("BaseNode", under=root, pos=(0, 0), size=(567, root_h - 40))
    c.rect("MessageText", under=root, pos=(0, box_h / 2 + 30), size=(540, 60))
    c.rect(field, under=root, pos=(0, -30), size=(540, box_h))
    msg, box = c.go("MessageText", under=root), c.go(field, under=root)
    text, ph = c.clone(msg, box, "Text"), c.clone(msg, box, "Placeholder")
    grey = {"r": 0.3, "g": 0.3, "b": 0.3, "a": 1.0}
    for go, s, col in ((msg, hint, grey), (text, "", grey), (ph, placeholder, dict(grey, a=0.5))):
        d = c.edit(c.comp(go, "UIText"))
        d.update({"m_Text": s, "m_Color": col, "m_FontStylePattern": 16})
        fd = d["m_FontData"]
        fd.update({"m_FontSize": 23, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 0})
        if go != msg:
            fd.update({"m_Alignment": 0 if multi_line else 3, "m_RichText": 0})
            c.rect(go, under=root, anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(-36, -20),
                   pivot=(0.5, 0.5))
    c.add_input_field(box, text, ph, limit, line_type=1 if multi_line else 0)
    return c.save(bundle, [(path, root)])


def party_name_edit():
    """ui/partyedit/name_edit: PartyNameEditPopupContentView (party edit -> rename): PartyNameInputField."""
    return input_popup("ui/partyedit/name_edit.assetbundle",
                       "ui/partyedit/name_edit/partynameeditpopupcontentview.prefab",
                       "PartyNameEditPopupContentView", "PartyNameInputField",
                       "パーティ名を入力してください（10文字まで）", "パーティ名", 10)


def user_name_edit():
    """ui/profile/user_name_edit: UserNameEditPopupContentView (profile -> name): UserNameInputField."""
    return input_popup("ui/profile/user_name_edit.assetbundle",
                       "ui/profile/user_name_edit/usernameeditpopupcontentview.prefab",
                       "UserNameEditPopupContentView", "UserNameInputField",
                       "ユーザー名を入力してください（10文字まで）", "ユーザー名", 10)


def comment_edit():
    """ui/profile/comment_edit: ProfileCommentEditPopupContentView (profile -> comment): CommentInputField.
    70 = ProfileMainView's COMMENT_ONE_ROW_MAX_NUM 14 x COMMENT_ROW_COUNT_NUM 5 (how much it shows)."""
    return input_popup("ui/profile/comment_edit.assetbundle",
                       "ui/profile/comment_edit/profilecommenteditpopupcontentview.prefab",
                       "ProfileCommentEditPopupContentView", "CommentInputField",
                       "コメントを入力してください（70文字まで）", "コメント", 70, multi_line=True)


def usertitle_select():
    """ui/profile/usertitle_select: ProfileUserTitleSelectMainView (UserTitleScrollView, ContentViewNode,
    ButtonViewNode: the decision PopupBaseButtonView is created under it) and its list cell
    ProfileUserTitleSelectPlateView (buttons: BaseImage (tap + long tap); text: UserTitleText; objects:
    SettingIconImage (the title in use), FocusImage (the selected one)). Layout like the user-icon select
    screen (list 1020x495 at y -54.5, button at y -265), two columns of 480x70 cells.
    Template: the present screen and its plate (UIButton + ButtonEventHandler, plain text, the pink
    title_tag_small badge from ui/common), all in ui/present."""
    c = Clone("ui/present.assetbundle")
    root = "ProfileUserTitleSelectMainView"
    c.rename("PresentMainView", root)
    for n in ("NpcCharacterViewNode", "PresentTabNode", "NoItemText"):
        c.remove(n, under=root)
    c.rename("PresentScrollView", "UserTitleScrollView", under=root)
    c.rename("AllReceiveButtonNode", "ButtonViewNode", under=root)
    w, h = 1020, 495
    c.rect("PresentListViewNode", under=root, pos=(0, -54.5), size=(w, h))
    for n in ("PresetListView", "BackgroundImage", "UserTitleScrollView"):
        c.rect(n, under=root, size=(w, h))
    c.rect("ButtonBaseImage", under=root, pos=(0, -265))
    c.rect("ButtonViewNode", under=root, size=(170, 56))
    grid = c.comp(c.go("ContentViewNode", under="PresentRecieveAllPopupContentView"), "GridLayoutGroup")
    c.move_component(grid, c.go("ContentViewNode", under=root), replace_cls="VerticalLayoutGroup")
    c.edit(grid).update({"m_Padding": {"m_Left": 15, "m_Right": 0, "m_Top": 16, "m_Bottom": 16},
                         "m_CellSize": {"x": 480.0, "y": 70.0}, "m_Spacing": {"x": 20.0, "y": 12.0},
                         "m_Constraint": 1, "m_ConstraintCount": 2})

    plate = "ProfileUserTitleSelectPlateView"
    c.rename("PresentPlateView", plate)
    c.rect(plate, size=(480, 70))
    full = dict(anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(0, 0), pivot=(0.5, 0.5))
    # BaseImage: the receive button (UIButton + ButtonEventHandler) on the pale info box.
    c.reparent("ReceiveButton", plate, under=plate)
    c.rename("ReceiveButton", "BaseImage", under=plate)
    c.remove("ReceiveButtonFixText", under=plate)
    c.rect("BaseImage", under=plate, **full)
    box = {"m_FileID": 2, "m_PathID": 5380001183062609500}  # global: popup_info_box (externals[1])
    c.set("BaseImage", "Image", under=plate, m_Sprite=box)
    # FocusImage: an orange tint over the box (no raycast, so taps reach BaseImage).
    tag = c.go("TimeLimitBaseImage", under=plate)
    focus = c.clone(tag, plate, "FocusImage")
    for ch in c.children(focus):
        c.remove(ch)
    c.rect(focus, **full)
    c.set(focus, "Image", m_Sprite=box, m_Color={"r": 1.0, "g": 0.62, "b": 0.1, "a": 0.45}, m_RaycastTarget=0)
    # UserTitleText: plain grey text.
    c.reparent("PresentContentText", plate, under=plate)
    c.rename("PresentContentText", "UserTitleText", under=plate)
    c.rect("UserTitleText", under=plate, anchor_min=(0, 0), anchor_max=(1, 1), pos=(-40, 0), size=(-120, -10),
           pivot=(0.5, 0.5))
    d = c.edit(c.comp(c.go("UserTitleText", under=plate), "UIText"))
    d.update({"m_Text": "", "m_FontStylePattern": 16, "m_RaycastTarget": 0})
    d["m_FontData"].update({"m_FontSize": 22, "m_MaxSize": 22, "m_MinSize": 12, "m_BestFit": 1, "m_Alignment": 3})
    # SettingIconImage: the pink tag with 設定中, at the right end.
    c.reparent(tag, plate)
    c.rename(tag, "SettingIconImage")
    c.remove("TimeLimitValueText", under=plate)
    c.rect(tag, anchor_min=(1, 0.5), anchor_max=(1, 0.5), pos=(-60, 0), size=(100, 26))
    tt = c.go("TimeLimitFixText", under=plate)
    c.rect(tt, anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(0, 0))
    c.edit(c.comp(tt, "UIText"))["m_Text"] = "設定中"
    c.edit(c.comp(tt, "UIText"))["m_FontData"]["m_Alignment"] = 4
    for n in ("BackGround", "BaseNode"):
        c.remove(n, under=plate)
    return c.save("ui/profile/usertitle_select.assetbundle", [
        ("ui/profile/usertitle_select/profileusertitleselectmainview.prefab", root),
        ("ui/profile/usertitle_select/profileusertitleselectplateview.prefab", plate)])


def party_auto_edit():
    """ui/partyedit/auto_edit: AutoPartyEditPopupView (party edit -> ユニットおまかせ編成), a whole popup:
    buttons CloseButton; objects ManaButtonGroup, StatusButtonGroup (UISortToggleButtonViews are added
    under them and joined to the group's ToggleGroup: PartyEditAutoEditPopupTask keeps one mana kind (6
    buttons) and one status sort kind (4)), PopupBaseButtonViewNode (編成/cancel buttons are created there).
    Template: the unit sort popup (ui/sort): its sort section (ToggleGroup + 6-column grid) twice, without
    the filter section and the reset button."""
    c = Clone("ui/sort.assetbundle")
    root = "AutoPartyEditPopupView"
    c.rename("UIUnitSortPopupView", root)
    bg = c.go("BackgroundImage", under=root)
    for n in ("FilterBackgroundImage", "ResetButton"):
        c.remove(n, under=root)
    mana = c.go("SortBackgroundImage", under=root)
    status = c.clone(mana, bg, "StatusBackgroundImage", index=1)
    c.edit(mana)["m_Name"] = "ManaBackgroundImage"
    for sec, group, title in ((mana, "ManaButtonGroup", "属性"), (status, "StatusButtonGroup", "ステータス")):
        tbase, buttons = c.children(sec)
        c.edit(buttons)["m_Name"] = group
        c.edit(c.comp(c.children(tbase)[0], "UIText"))["m_Text"] = title
    return c.save("ui/partyedit/auto_edit.assetbundle",
                  [("ui/partyedit/auto_edit/autopartyeditpopupview.prefab", root)])


def text_like(c, src, parent, name, text, pos, size, align=3, pivot=(0, 0.5)):
    """A copy of UIText GameObject `src` under `parent`, centre-anchored at pos."""
    g = c.clone(src, parent, name)
    for ch in c.children(g):
        c.remove(ch)
    c.rect(g, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=pos, size=size, pivot=pivot)
    d = c.edit(c.comp(g, "UIText"))
    d["m_Text"] = text
    d["m_FontData"]["m_Alignment"] = align
    return g


def tanzo_recipe_sale():
    """ui/tanzo/recipe_sale: TanzoRecipeSaleMainView (forging -> recipe sale) and the list prefab
    TanzoRecipeInfoPlateListSaleView (class TanzoRecipeInfoPlateListView: CardListViewBase, same names as
    the cached recipe list and equipment sale lists). Main view names: buttons AutoSelectSettingButton;
    texts Rare1..5NumText (setRaritySaleNum), GameMoneyNumText (setAcquiredGoldNum), AutoSelectRarityText;
    objects TanzoRecipeInfoPlateListViewNode, AutoSelectButtonViewNode, DecisionButtonViewNode.
    Template: the equipment sale screen (ui/equip/sale), without tabs, list 40 px shorter, plus a summary
    row (selected count per rarity, gold to get) built from its texts; the list uses the recipe list's
    grid (235x160 cells, 4 columns)."""
    c = Clone("ui/equip/sale.assetbundle")
    root, lst = "TanzoRecipeSaleMainView", "TanzoRecipeInfoPlateListSaleView"
    c.rename("EquipSaleMainView", root)
    c.rename("EquipmentCardSaleListView", lst)
    c.remove("EquipmentTabNode", under=root)
    c.rename("EquipmentListViewNode", "TanzoRecipeInfoPlateListViewNode", under=root)
    c.rename("AutoSelectButtonNode", "AutoSelectButtonViewNode", under=root)
    c.rename("DecisionButtonNode", "DecisionButtonViewNode", under=root)
    c.rect("TanzoRecipeInfoPlateListViewNode", under=root, pos=(0, -6), size=(998, 400))
    c.rect(lst, size=(998, 400))
    c.rect("BackgroundImage", under=lst, size=(998, 400))
    c.edit(c.comp(c.go("ContentViewNode", under=lst), "GridLayoutGroup")).update({
        "m_Padding": {"m_Left": 8, "m_Right": 0, "m_Top": 7, "m_Bottom": 7},
        "m_CellSize": {"x": 235.0, "y": 160.0}, "m_Spacing": {"x": 8.0, "y": 8.0},
        "m_Constraint": 1, "m_ConstraintCount": 4})
    c.edit(c.comp(c.go("DescriptionText", under=lst), "UIText"))["m_Text"] = "売却したいレシピを選択してください。"
    # Summary row: a pale box with ★1..★5 counts and the gold to get.
    popup = "EquipSaleConfirmationPopupContentView"
    panel = c.clone(c.go("InfoBase", under=popup), c.go(root), "SaleInfoBase")
    for ch in c.children(panel):
        c.remove(ch)
    c.rect(panel, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(0, -226), size=(998, 34), pivot=(0.5, 0.5))
    src = c.go("DescriptionText", under=lst)
    for i in range(1, 6):
        x = -480 + (i - 1) * 125
        text_like(c, src, panel, f"Rare{i}FixedText", f"★{i}", (x, 0), (40, 24))
        text_like(c, src, panel, f"Rare{i}NumText", "0", (x + 42, 0), (70, 24))
    gold = c.clone(c.go("GoldIconImage", under=popup), panel, "GoldIconImage")
    c.rect(gold, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(170, 0), size=(30, 31))
    text_like(c, src, panel, "GoldFixedText", "獲得ゴールド", (192, 0), (130, 24))
    text_like(c, src, panel, "GameMoneyNumText", "0", (330, 0), (150, 24), align=5, pivot=(0, 0.5))
    return c.save("ui/tanzo/recipe_sale.assetbundle", [
        ("ui/tanzo/recipe_sale/tanzorecipesalemainview.prefab", root),
        ("ui/tanzo/recipe_sale/tanzorecipeinfoplatelistsaleview.prefab", lst)])


def tanzo_recipe_sale_confirm():
    """ui/tanzo/popup/recipe_sale_confirm_popup: TanzoRecipeSaleConfirmPopupContentView, texts PrevNumText,
    NextNumText (setCostNum: gold before -> after), MessageText (setSaleNum: a formatted UIString).
    Template: the equipment sale confirm popup without its count text and warnings."""
    c = Clone("ui/equip/sale.assetbundle")
    root = "TanzoRecipeSaleConfirmPopupContentView"
    c.rename("EquipSaleConfirmationPopupContentView", root)
    for n in ("SaleNumText", "WarningMessageGroup"):
        c.remove(n, under=root)
    c.rename("CurrentMoneyParamText", "PrevNumText", under=root)
    c.rename("ConsumedMoneyParamText", "NextNumText", under=root)
    c.edit(c.comp(c.go("FixedText", under=root), "UIText"))["m_Text"] = "所持ゴールド"
    c.set(root, "LayoutElement", m_MinHeight=300.0)
    return c.save("ui/tanzo/popup/recipe_sale_confirm_popup.assetbundle", [
        ("ui/tanzo/popup/recipe_sale_confirm_popup/tanzorecipesaleconfirmpopupcontentview.prefab", root)])


def ranking_reward_list():
    """ui/quest/event/ranking/popup/reward_list (ranking event -> 報酬一覧): three prefabs, none cached.
    QuestRankingEventRewardListPopupMainView: button WindowCloseButton; toggles RankingRewardToggle,
    ScoreRewardToggle; objects ScrollView, ContentViewNode, SelfRankingOrderGroup, SelfScoreGroup (one
    shown per tab); texts SelfOrderNumText, SelfScoreNumText (OrderNumText/OrderTopNumText/
    OrderBottomNumText are looked up but this popup never sets them: left out).
    QuestRankingEventRewardListPlateView (one reward bracket): image BackgroundImage (its sprite is
    set by code: ui/common_ranking ranking_card_NN, 502x121); objects FocusFrame (player's bracket),
    CardViewNode, CardViewPadding, TopRankGroup (OrderNumText + OrderFixedText 位), OtherRankGroup
    (OrderTopNumText～OrderBottomNumText), ScoreGroup (ScorePointNumText), FinishFilter (score reached).
    QuestRankingEventRewardListItemView (one reward): CardViewNode, ItemNumText.
    Template: ui/equip/sale (UIToggle, scroll list, buttons, outlined texts); frame list_box_01 and tab
    sprites from ui/common, close button from global, plate and focus frame from ui/common_ranking (new
    dependency). The plate copies the cached cooking level-reward plate (ui/cooking/popup/level_reward_popup:
    same 502x121 ranking_card_04 background, FinishFilter = that sprite in black at 50%, counts as "×N" in
    style 37 at the card's bottom right). Text style patterns from the cached ranking screen (67 rank
    numbers, 22 white labels).
    Card size: addUIRewardCardView rescales each card to the plate's own CardViewNode sizeDelta (not the
    item's), so that node is card-sized (78x78) and its HorizontalLayoutGroup lines the items up from the
    left; up to 4 rewards per bracket (RankingEventOrderReward), 1 per score reward.
    達成済み: shown by the client for score >= needScore, and on the ranking tab by its own order test."""
    c = Clone("ui/equip/sale.assetbundle")
    common, cr = 2, c.add_external("ui/common_ranking.assetbundle")
    sp = lambda f, p: {"m_FileID": f, "m_PathID": p}
    root, frame = "QuestRankingEventRewardListPopupMainView", "BackgroundImage"
    c.rename("EquipmentCardSaleListView", root)
    c.rect(root, size=(1136, 640))
    c.rect(frame, under=root, size=(740, 590), pos=(0, 0))
    fr = c.go(frame, under=root)
    label = c.go("NumInfoText", under=root)

    def text(parent, name, s, pos, size, pattern, font, align=4, pivot=(0.5, 0.5)):
        g = text_like(c, label, parent, name, s, pos, size, align=align, pivot=pivot)
        d = c.edit(c.comp(g, "UIText"))
        d["m_FontStylePattern"] = pattern
        d["m_FontData"].update({"m_FontSize": font, "m_MaxSize": font, "m_BestFit": 0})
        return g
    text(fr, "TitleText", "報酬一覧", (0, 262), (300, 30), 6, 26)
    close = c.clone(c.go("SortButton", under=root), fr, "WindowCloseButton")
    for ch in c.children(close):
        c.remove(ch)
    c.rect(close, anchor_min=(1, 1), anchor_max=(1, 1), pos=(5, -7), size=(46, 40), pivot=(0.5, 0.5))
    c.set(close, "Image", m_Sprite=sp(1, 4492642284071778589))  # global (ui/common gave a white box)
    # Tabs: UIToggles drawn like the common list tabs.
    for i, (name, s) in enumerate((("RankingRewardToggle", "ランキング報酬"), ("ScoreRewardToggle", "スコア報酬"))):
        t = c.clone(c.go("SortByToggle", under=root), fr, name)
        c.rect(t, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(-275 + i * 155, 212), size=(150, 40))
        bg = c.children(t)[0]
        check = c.children(bg)[0]
        c.rect(bg, size=(150, 40), pos=(0, 0))
        c.rect(check, size=(150, 40), pos=(0, 0))
        c.set(bg, "Image", m_Sprite=sp(common, -970911693005681972), m_Type=1)
        c.set(check, "Image", m_Sprite=sp(common, -1543323896325813917), m_Type=1)
        lab = c.clone(c.go("SortNameText", under=root), t, "TabText")
        c.rect(lab, pos=(0, -1), size=(130, 20))
        c.edit(c.comp(lab, "UIText"))["m_Text"] = s
    # Tabs in one group, the score tab on in the prefab: the client opens with setOn(ranking, true) then
    # setOn(score, false), and only a change redraws a tab, so the group must switch the score tab off
    # (cached tab pairs, e.g. ui/shop/stone_buy, also sit in a ToggleGroup with one tab on).
    c.add_toggle_group(c.go(frame, under=root), [c.go(n, under=root) for n in ("RankingRewardToggle", "ScoreRewardToggle")],
                       c.go("ScoreRewardToggle", under=root))
    # The player's own order or score (dark box with a white label).
    for name, s, num in (("SelfRankingOrderGroup", "あなたの順位", "SelfOrderNumText"),
                         ("SelfScoreGroup", "あなたのスコア", "SelfScoreNumText")):
        g = c.clone(c.go("NumBackgroundImage", under=root), fr, name)
        c.rect(g, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(195, 212), size=(300, 34), pivot=(0.5, 0.5))
        info, slash = c.children(g)
        c.edit(c.comp(info, "UIText"))["m_Text"] = s
        c.rect(info, pos=(-70, 0), size=(140, 18))
        for ch in c.children(slash):
            c.remove(ch)
        c.edit(slash)["m_Name"] = num
        c.rect(slash, pos=(70, 0), size=(140, 22))
        d = c.edit(c.comp(slash, "UIText"))
        d["m_Text"] = ""
        d["m_FontData"].update({"m_FontSize": 20, "m_Alignment": 5})
    c.rename("CardScrollView", "ScrollView", under=root)
    top, bottom = 112, 8  # tabs end 103 px below the frame's top
    c.rect("ScrollView", under=root, pos=(0, (bottom - top) / 2), size=(-6, -(top + bottom)))
    c.edit(c.comp(c.go("ContentViewNode", under=root), "GridLayoutGroup")).update({
        "m_Padding": {"m_Left": 97, "m_Right": 0, "m_Top": 10, "m_Bottom": 10},
        "m_CellSize": {"x": 502.0, "y": 121.0}, "m_Spacing": {"x": 0.0, "y": 10.0},
        "m_Constraint": 1, "m_ConstraintCount": 1})

    # Plate: a new root made from the filter-icon node (a plain RectTransform).
    plate = c.clone(c.go("FilterIconLayout", under=root), c.go(root), "QuestRankingEventRewardListPlateView")
    for ch in c.children(plate):
        c.remove(ch)
    c.edit(c.rt(plate))["m_Father"] = {"m_FileID": 0, "m_PathID": 0}
    kids = c.edit(c.rt(c.go(root)))["m_Children"]
    kids[:] = [k for k in kids if k["m_PathID"] != c.rt(plate)]
    c.rect(plate, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(0, 0), size=(502, 121), pivot=(0.5, 0.5))
    full = dict(anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(0, 0), pivot=(0.5, 0.5))

    def image(name, sprite, **rect):
        g = c.clone(c.go("NumBackgroundImage", under=root), plate, name)
        for ch in c.children(g):
            c.remove(ch)
        c.rect(g, **rect)
        c.set(g, "Image", m_Sprite=sprite, m_RaycastTarget=0, m_Type=0)
        return g
    image("BackgroundImage", sp(cr, 5576147472171730580), **full)
    fo = image("FocusFrame", sp(cr, -1144795876580658870), anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5),
               pos=(0, 0), size=(524, 143), pivot=(0.5, 0.5))
    c.set(fo, "Image", m_Type=1)

    def group(name):
        g = c.clone(c.go("FilterIconLayout", under=root), plate, name)
        for ch in c.children(g):
            c.remove(ch)
        c.rect(g, anchor_min=(0, 0.5), anchor_max=(0, 0.5), pos=(70, 0), size=(130, 100), pivot=(0.5, 0.5))
        return g
    g = group("TopRankGroup")
    text(g, "OrderNumText", "1", (-12, 4), (90, 56), 67, 52, align=5)
    text(g, "OrderFixedText", "位", (46, -6), (30, 24), 67, 21)
    g = group("OtherRankGroup")
    text(g, "OrderTopNumText", "11", (0, 24), (130, 30), 67, 26)
    text(g, "WaveFixedText", "～", (0, 2), (130, 20), 67, 18)
    text(g, "OrderBottomNumText", "50", (-8, -22), (100, 30), 67, 26)
    text(g, "BottomFixedText", "位", (50, -26), (30, 22), 67, 18)
    g = group("ScoreGroup")
    text(g, "ScorePointNumText", "0", (0, 8), (130, 30), 67, 24)
    text(g, "PtFixedText", "Pt", (0, -22), (60, 22), 67, 18)
    card = 78

    def hlayout(name, parent, align, spacing, control_width):
        g = c.clone(c.go("HeadButtonGroup", under=root), parent, name)
        for ch in c.children(g):
            c.remove(ch)
        c.set(g, "HorizontalLayoutGroup", m_Spacing=float(spacing), m_ChildAlignment=align,
              m_ChildControlWidth=control_width, m_ChildControlHeight=0,
              m_ChildForceExpandWidth=0, m_ChildForceExpandHeight=0,
              m_Padding={"m_Left": 0, "m_Right": 0, "m_Top": 0, "m_Bottom": 0})
        c.set(g, "ContentSizeFitter", m_HorizontalFit=0, m_VerticalFit=0)  # keep the size set here
        return g
    cards = hlayout("CardViewNode", plate, 3, 6, 0)  # MiddleLeft
    c.rect(cards, anchor_min=(0, 0.5), anchor_max=(0, 0.5), pos=(140, 0), size=(card, card), pivot=(0, 0.5))
    pad = c.clone(c.go("FilterIconLayout", under=root), plate, "CardViewPadding")
    for ch in c.children(pad):
        c.remove(ch)
    c.rect(pad, anchor_min=(0, 0.5), anchor_max=(0, 0.5), pos=(136, 0), size=(4, card), pivot=(0, 0.5))
    fin = image("FinishFilter", sp(cr, 5576147472171730580), **full)
    c.set(fin, "Image", m_Color={"r": 0.0, "g": 0.0, "b": 0.0, "a": 0.5})
    g = text(fin, "FinishFixedText", "達成済み", (-12, -5), (120, 22), 22, 18, align=5, pivot=(1, 1))
    c.rect(g, anchor_min=(1, 1), anchor_max=(1, 1))

    # Item: a card with its count under it.
    item = c.clone(c.go("FilterIconLayout", under=root), c.go(root), "QuestRankingEventRewardListItemView")
    for ch in c.children(item):
        c.remove(ch)
    c.edit(c.rt(item))["m_Father"] = {"m_FileID": 0, "m_PathID": 0}
    kids[:] = [k for k in kids if k["m_PathID"] != c.rt(item)]
    c.rect(item, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(0, 0), size=(card, card), pivot=(0.5, 0.5))
    node = c.clone(c.go("FilterIconLayout", under=root), item, "CardViewNode")
    for ch in c.children(node):
        c.remove(ch)
    c.rect(node, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(0, 0), size=(card, card), pivot=(0.5, 0.5))
    # "×N" at the card's bottom right, as in the cooking plate's RewardNumGroup (texts sized by the layout).
    num = hlayout("RewardNumGroup", item, 5, -1, 1)  # MiddleRight
    c.rect(num, anchor_min=(1, 0), anchor_max=(1, 0), pos=(-3, 11), size=(card, 20), pivot=(1, 0.5))
    for name, s, size in (("FixedText", "×", 15), ("ItemNumText", "1", 17)):
        g = text(num, name, s, (0, 0), (0, 20), 37, size, align=5)
        c.rect(g, anchor_min=(0, 0), anchor_max=(0, 0))

    for n in ("FixedShadowTopImage", "HeadButtonGroup", "FilterIconLayout", "NumBackgroundImage", "DescriptionText"):
        c.remove(n, under=root)
    base = "ui/quest/event/ranking/popup/reward_list/"
    return c.save("ui/quest/event/ranking/popup/reward_list.assetbundle", [
        (base + "questrankingeventrewardlistpopupmainview.prefab", root),
        (base + "questrankingeventrewardlistplateview.prefab", "QuestRankingEventRewardListPlateView"),
        (base + "questrankingeventrewardlistitemview.prefab", "QuestRankingEventRewardListItemView")])


def ex_shop():
    """ui/shop/ex_shop: ShopExShopMainView (: ShopExchangesMainViewBase, like the cached exchange shops).
    Base names ScrollView, ContentViewNode, ShopExchangesBuyConfirmGroup, ShopExchangesBuyConfirmPlateViewNode;
    own names ShopTopButton, ShopExchangesBuyConfirmNonTapFilter, ExchangeItemTabNode,
    StoneRecoveryButtonViewNode (a StoneRecoveryButtonView is created under it). No entry point in v1.23.0
    (see protocol.md, Shop): built so the screen works once one exists. Template: the limited-exchange
    shop without its currency box and end-time badge; the node sits where the currency box was."""
    c = Clone("ui/shop/limited_exchanges.assetbundle")
    root = "ShopExShopMainView"
    c.rename("ShopLimitedExchangesMainView", root)
    node = c.clone(c.go("ShopExchangesBuyConfirmPlateViewNode", under=root), c.go(root), "StoneRecoveryButtonViewNode",
                   index=1)
    c.rect(node, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(0, 160), size=(316, 40), pivot=(0.5, 0.5))
    for n in ("PossessionBaseImage", "EndTimeBaseImage"):
        c.remove(n, under=root)
    return c.save("ui/shop/ex_shop.assetbundle", [("ui/shop/ex_shop/shopexshopmainview.prefab", root)])


# --- account transfer (ui/passing_code, ui/title/transfer), all from global.assetbundle --------------
# global holds the popup frame (PopupBaseView: window, CloseButton, ButtonNode), the message text
# (PopupBaseMessageView), the popup button (PopupBaseButtonView) and their art; externalize() keeps that
# art in global. Texts the client never sets are written here (Japanese, like the rest of the game).

GLOBAL = "global.assetbundle"
INFO_BOX = 5380001183062609500  # global: popup_info_box (a framed pale box)
GREY = {"r": 0.298, "g": 0.298, "b": 0.298, "a": 1.0}


def g_text(c, parent, name, text, pos, size, font=22, align=4, pivot=(0.5, 0.5), color=GREY):
    g = text_like(c, c._msg, parent, name, text, pos, size, align=align, pivot=pivot)
    d = c.edit(c.comp(g, "UIText"))
    d["m_Color"] = color
    d["m_FontData"].update({"m_FontSize": font, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 1,
                            "m_LineSpacing": 1.0})
    return g


def g_node(c, parent, name, pos=(0, 0), size=(0, 0), layout=None):
    """An empty node (a see-through copy of PopupBaseView's FixedLineImage). layout=(w, h) makes it
    the size its parent's layout group gives it; otherwise it is placed at pos, size."""
    g = c.clone(c.go("FixedLineImage", under=c._frame), parent, name)
    c.set(g, "Image", m_Color={"r": 1.0, "g": 1.0, "b": 1.0, "a": 0.0}, m_Sprite={"m_FileID": 0, "m_PathID": 0},
          m_RaycastTarget=0)
    if layout:
        w, h = map(float, layout)
        c.set(g, "LayoutElement", m_IgnoreLayout=0, m_MinWidth=w, m_MinHeight=h, m_PreferredWidth=w, m_PreferredHeight=h)
    else:
        c.rect(g, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=pos, size=size, pivot=(0.5, 0.5))
    return g


def g_input(c, parent, name, pos, size, placeholder, limit, password=False, read_only=False, font=24):
    """A UIInputField on the info box sprite. Validation: letters and digits (TransferConst's rule and
    the server's transfer codes); passwords are masked."""
    box = c.clone(c.go("FixedLineImage", under=c._frame), parent, name)
    c.set(box, "Image", m_Sprite={"m_FileID": 0, "m_PathID": INFO_BOX}, m_Type=1, m_RaycastTarget=1)
    c.rect(box, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=pos, size=size, pivot=(0.5, 0.5))
    text = g_text(c, box, "Text", "", (0, 0), (0, 0), font=font)
    ph = g_text(c, box, "Placeholder", placeholder, (0, 0), (0, 0), font=font - 4, color=dict(GREY, a=0.5))
    for g in (text, ph):
        c.rect(g, anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(-24, -8), pivot=(0.5, 0.5))
        c.edit(c.comp(g, "UIText"))["m_FontData"].update({"m_RichText": 0, "m_VerticalOverflow": 0})
    mb = c.add_input_field(box, text, ph, limit)
    d = c.edit(mb)
    d["m_CharacterValidation"] = 0 if read_only else 3
    if password:
        d.update({"m_ContentType": 7, "m_InputType": 2})
    if read_only:
        d["m_ReadOnly"] = 1
    return box


def g_clone():
    c = Clone(GLOBAL)
    c._frame = "PopupBaseView"
    for p in c.gos("PopupBaseMessageView"):
        c._msg = c.go("MessageText", under=p)
    assert c.kind(INFO_BOX) == "Sprite"
    return c


def passing_code():
    """ui/passing_code (header menu, transfer code entry: PassingCodePopupTask), two popup contents:
    PassingCodePasswordPopupContentView (PasswordInputField, PasswordConfirmInputField: the client checks
    both match and TransferPasswordCheckUtility: 4-20 letters/digits) and PassingCodeIssuePopupContentView
    (CodeInputField: setCode writes the issued code; CopyButton copies it). The popup frame, title and
    OK/close buttons come from PopupBaseView at run time."""
    c = g_clone()
    pw = "PassingCodePasswordPopupContentView"
    issue = "PassingCodeIssuePopupContentView"
    c.clone_root("PopupBaseMessageView", issue)
    c.rename("PopupBaseMessageView", pw)
    w = 588
    grp = g_node(c, c.go(pw), "ContentGroup", layout=(w, 300))
    g_text(c, grp, "FixedMessageText", "引き継ぎ用のパスワードを設定してください。\n（半角英数字 4〜20 文字）",
           (0, 112), (w, 64))
    g_text(c, grp, "FixedPasswordText", "パスワード", (-260, 56), (300, 30), font=20, align=3, pivot=(0, 0.5))
    g_input(c, grp, "PasswordInputField", (0, 18), (520, 56), "パスワード", 20, password=True)
    g_text(c, grp, "FixedPasswordConfirmText", "パスワード（確認）", (-260, -44), (300, 30), font=20, align=3,
           pivot=(0, 0.5))
    g_input(c, grp, "PasswordConfirmInputField", (0, -82), (520, 56), "もう一度入力", 20, password=True)
    grp = g_node(c, c.go(issue), "ContentGroup", layout=(w, 260))
    g_text(c, grp, "FixedMessageText", "引き継ぎコードを発行しました。\n新しい端末では、タイトル画面の引き継ぎから"
           "\nこのコードとパスワードを入力してください。", (0, 82), (w, 96), font=20)
    g_input(c, grp, "CodeInputField", (-90, -10), (380, 64), "", 0, read_only=True, font=30)
    btn = c.clone(c.go("UIButton", under="PopupBaseButtonView"), grp, "CopyButton")
    c.rect(btn, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pos=(196, -10), pivot=(0.5, 0.5))
    c.edit(c.comp(c.go("ButtonText", under=btn), "UIText"))["m_Text"] = "コピー"
    g_text(c, grp, "FixedNoteText", "コードを発行し直すと、前のコードは使えなくなります。", (0, -90), (w, 30), font=18)
    for root in (pw, issue):
        c.remove("MessageText", under=root)
    c.externalize([pw, issue])
    return c.save("ui/passing_code.assetbundle", [
        ("ui/passing_code/passingcodepasswordpopupcontentview.prefab", pw),
        ("ui/passing_code/passingcodeissuepopupcontentview.prefab", issue)])


def title_transfer():
    """ui/title/transfer (title screen, transfer button: UITitleConfirmTransferCodeTask):
    TitleInputTransferCodePopupContentView, a whole popup window of its own (UIInputViewBase): buttons
    CloseButton; objects ButtonNode (the view adds its キャンセル and OK PopupBaseButtonViews there);
    inputs TransferCodeInputField, PasswordInputField (checkInput: code not blank, password per
    TransferConst). Template: PopupBaseView itself, with a title and the two fields in ContentNode.
    TitleConfirmTransferAccountPopupContentView, a popup content (TitleConfirmTransferAccountPopupTask):
    texts UserNameText, UserTitleNameText, LevelText, UnitPossessionText; objects UIUserIconViewNode
    (createUserIconView puts the icon there). Filled from OtherOwnerInfoFetch of the code's owner."""
    c = g_clone()
    win, conf = "TitleInputTransferCodePopupContentView", "TitleConfirmTransferAccountPopupContentView"
    c.rename("PopupBaseView", win)
    c._frame = win
    c.rename("PopupBaseMessageView", conf)
    w = 588
    grp = g_node(c, c.go("ContentNode", under=win), "ContentGroup", layout=(w, 330))
    g_text(c, grp, "FixedTitleText", "データ引き継ぎ", (0, 140), (w, 40), font=30)
    g_text(c, grp, "FixedMessageText", "引き継ぎコードとパスワードを入力してください。", (0, 98), (w, 30), font=20)
    g_text(c, grp, "FixedTransferCodeText", "引き継ぎコード", (-260, 56), (300, 30), font=20, align=3, pivot=(0, 0.5))
    g_input(c, grp, "TransferCodeInputField", (0, 18), (520, 56), "英数字 12 文字", 12)
    g_text(c, grp, "FixedPasswordText", "パスワード", (-260, -44), (300, 30), font=20, align=3, pivot=(0, 0.5))
    g_input(c, grp, "PasswordInputField", (0, -82), (520, 56), "パスワード", 20, password=True)
    grp = g_node(c, c.go(conf), "ContentGroup", layout=(w, 250))
    g_text(c, grp, "FixedMessageText", "このアカウントを引き継ぎます。よろしいですか？", (0, 100), (w, 30), font=20)
    g_node(c, grp, "UIUserIconViewNode", pos=(-200, -15), size=(120, 120))
    g_text(c, grp, "UserNameText", "", (-120, 42), (380, 34), font=26, align=3, pivot=(0, 0.5))
    g_text(c, grp, "UserTitleNameText", "", (-120, 8), (380, 28), font=20, align=3, pivot=(0, 0.5))
    g_text(c, grp, "FixedLevelText", "ランク", (-120, -32), (200, 28), font=20, align=3, pivot=(0, 0.5))
    g_text(c, grp, "LevelText", "", (260, -32), (160, 28), font=22, align=5, pivot=(1, 0.5))
    g_text(c, grp, "FixedUnitPossessionText", "所持ユニット数", (-120, -66), (200, 28), font=20, align=3, pivot=(0, 0.5))
    g_text(c, grp, "UnitPossessionText", "", (260, -66), (160, 28), font=22, align=5, pivot=(1, 0.5))
    c.remove("MessageText", under=conf)
    c.externalize([win, conf])
    return c.save("ui/title/transfer.assetbundle", [
        ("ui/title/transfer/titleinputtransfercodepopupcontentview.prefab", win),
        ("ui/title/transfer/titleconfirmtransferaccountpopupcontentview.prefab", conf)])


# --- help (ui/help) -----------------------------------------------------------------------------

COMMON = "ui/common.assetbundle"
LIST_BUTTON = -4153541050712273086       # ui/common: list_button_base (white frame, 33x44, sliced)
LIST_BUTTON_PUSH = 4688874680974606170   # ui/common: list_button_base_push (the same in blue)


def help_list():
    """ui/help (menu -> ヘルプ: HelpListScene), three prefabs and two sprites (UIHelpFilePathUtility):
    HelpListMainView: texts TitleText (setTitle: the topic's title); objects ContentViewNode (one
    HelpListPlateView per top-level Help row, parentHelpId 0) and WebViewNode (a native WebView sized to
    it shows the topic's bodyUrl). HelpListPlateView: button PlateButton (toggles the topic list), text
    TitleText (caption), image PlateButton (sprite help_list_button_01 closed / _02 open), object
    HelpListSubPlateViewNode (one HelpListSubPlateView per child row; shown/hidden by the plate; the
    client never sets it at start, so the prefab starts it hidden). HelpListSubPlateView: button
    SubPlateButton, text TitleText. Template: the information list (scroll list of plates with
    a title text); the list becomes a left column, the right side gets the title and the web view.
    Plates grow with their topic list: layout groups all the way down and a ContentSizeFitter on the
    list content (no cached UI bundle type: added like ToggleGroup)."""
    c = Clone("ui/information.assetbundle")
    main, plate, sub = "HelpListMainView", "HelpListPlateView", "HelpListSubPlateView"
    closed = c.import_object(COMMON, LIST_BUTTON, m_Name="help_list_button_01")
    opened = c.import_object(COMMON, LIST_BUTTON_PUSH, m_Name="help_list_button_02")
    vlg = c.comp(c.go("ContentViewNode", under="InformationMainView"), "VerticalLayoutGroup")
    le = c.comp(c.go("InformationPopupContentView"), "LayoutElement")
    empty = c.go("PagerButtonViewNode", under="PastInformationMainView")  # RectTransform only
    stack = dict(m_ChildAlignment=0, m_ChildForceExpandWidth=1, m_ChildForceExpandHeight=0,
                 m_ChildControlWidth=1, m_ChildControlHeight=1)

    def height(go, h):
        c.add_copy(go, le, m_MinWidth=-1.0, m_MinHeight=float(h), m_PreferredHeight=float(h))

    def plate_like(root, button, h, font, sprite=None):
        for n in ("NewIconImage", "OpenTimeText"):
            c.remove(n, under=root)
        c.rename("PlateButton", button, under=root)
        if sprite:
            c.set(button, "Image", under=root, m_Sprite={"m_FileID": 0, "m_PathID": sprite}, m_Type=1)
        c.rect(button, under=root, anchor_min=(0, 0), anchor_max=(1, 1), pos=(0, 0), size=(0, 0))
        c.rect("ArrowImage", under=root, anchor_min=(1, 0.5), anchor_max=(1, 0.5), pos=(-22, 0),
               size=(12, 21) if font < 22 else (14, 25))
        c.rect("TitleText", under=root, anchor_min=(0, 0), anchor_max=(1, 1), pos=(-10, 0), size=(-60, 0))
        c.edit(c.comp(c.go("TitleText", under=root), "UIText"))["m_FontData"].update(
            {"m_FontSize": font, "m_Alignment": 3, "m_HorizontalOverflow": 0, "m_VerticalOverflow": 0})
        c.rect(root, size=(300, h))

    # Topic row (a second copy of the information plate).
    c.clone_root("InformationPlateView", sub)
    plate_like(sub, "SubPlateButton", 50, 20)
    height(c.go(sub), 50)
    # The client keeps no "current topic" state; Unity's Selected state (set on press, kept until
    # another press elsewhere) is the only highlight a bundle can give. Gold on the near-white row
    # sprite instead of the template's barely visible 0.96 grey.
    c.edit(c.comp(c.go("SubPlateButton", under=sub), "UIButton"))["m_Colors"]["m_SelectedColor"] = {
        "r": 1.0, "g": 0.8, "b": 0.42, "a": 1.0}

    # Category plate: the button, then its topic list.
    c.rename("InformationPlateView", plate)
    plate_like(plate, "PlateButton", 52, 22, sprite=closed)
    height(c.go("PlateButton", under=plate), 52)
    c.add_copy(plate, vlg, m_Padding={"m_Left": 0, "m_Right": 0, "m_Top": 0, "m_Bottom": 0}, m_Spacing=4.0, **stack)
    node = c.clone(empty, c.go(plate), "HelpListSubPlateViewNode")
    c.add_copy(node, vlg, m_Padding={"m_Left": 18, "m_Right": 0, "m_Top": 0, "m_Bottom": 6}, m_Spacing=4.0, **stack)
    c.edit(node)["m_IsActive"] = 0

    # Main view: the list on the left, title and web page on the right.
    c.rename("InformationMainView", main)
    c.remove("FixedImage", under=main)
    bg = c.go("BackgroundImage", under=main)
    list_w = 340
    c.rect("ScrollView", under=main, anchor_min=(0, 0), anchor_max=(0, 1), pivot=(0, 0.5), pos=(3, 0),
           size=(list_w, -6))
    c.rect("Viewport", under=main, pos=(6, -10), size=(-30, -20))
    c.rect("Scrollbar", under=main, pos=(-8, -10), size=(6, -20))
    content = c.go("ContentViewNode", under=main)
    c.edit(c.comp(content, "VerticalLayoutGroup")).update(
        m_Padding={"m_Left": 6, "m_Right": 6, "m_Top": 8, "m_Bottom": 8}, m_Spacing=6.0, **stack)
    c.add_builtin(content, "ContentSizeFitter", "UnityEngine.UI", "UnityEngine.UI.dll",
                  m_HorizontalFit=0, m_VerticalFit=2)  # PreferredSize
    right_x = (3 + list_w + 12 + 1020 - 12) / 2 - 510  # centre of the space right of the list
    right_w = 1020 - 12 - (3 + list_w + 12)
    title_src = c.go("TitleText", under=sub)
    t = text_like(c, title_src, bg, "TitleText", "ヘルプ", (right_x, 232), (right_w, 40), align=4, pivot=(0.5, 0.5))
    c.edit(c.comp(t, "UIText"))["m_FontData"].update({"m_FontSize": 26, "m_HorizontalOverflow": 0})
    hint = text_like(c, title_src, bg, "FixedHintText", "左の一覧から項目を選んでください。", (right_x, -10),
                     (right_w, 40), align=4, pivot=(0.5, 0.5))
    c.edit(c.comp(hint, "UIText"))["m_FontData"]["m_FontSize"] = 22
    web = c.clone(empty, bg, "WebViewNode")
    c.rect(web, anchor_min=(0.5, 0.5), anchor_max=(0.5, 0.5), pivot=(0.5, 0.5), pos=(right_x, -24),
           size=(right_w, 446))
    return c.save("ui/help.assetbundle", [
        ("ui/help/helplistmainview.prefab", main),
        ("ui/help/helplistplateview.prefab", plate),
        ("ui/help/helplistsubplateview.prefab", sub),
        ("ui/help/help_list_button_01.png", closed),
        ("ui/help/help_list_button_02.png", opened)])


def title_icon(src):
    """The header menu's 'back to title' icon: menu_m_help (234x56 RGBA, the button with its blue
    icon band) with the '?' painted out and a door-and-arrow drawn in the game's style (white, dark
    blue outline). Returns raw RGBA32 rows bottom-up, as Unity stores them."""
    from PIL import Image, ImageDraw, ImageFilter
    im = src.convert("RGBA")
    px = im.load()
    box = (16, 9, 47, 47)

    def blue(p):
        r, g, b, a = p
        return b > 180 and r < 120 and g < 200

    for y in range(box[1], box[3]):
        row = [x for x in range(box[0] - 6, box[2] + 6) if blue(px[x, y])]
        for x in range(box[0], box[2]):
            if not blue(px[x, y]):
                left = max((c for c in row if c < x), default=None)
                right = min((c for c in row if c > x), default=None)
                c = px[left if left is not None else right, y] if right is None or left is None else \
                    tuple((a + b) // 2 for a, b in zip(px[left, y], px[right, y]))
                px[x, y] = c
    # Glyph at 4x, then down-sampled: a door frame, and an arrow leaving it to the left.
    S = 4
    g = Image.new("L", (234 * S, 56 * S), 0)
    dr = ImageDraw.Draw(g)
    dr.rectangle((25 * S, 13 * S, 41 * S, 43 * S), outline=255, width=3 * S)    # door frame
    dr.polygon([(36 * S, 15 * S), (36 * S, 41 * S), (30 * S, 44 * S), (30 * S, 18 * S)], fill=255)  # open leaf
    dr.line((14 * S, 28 * S, 27 * S, 28 * S), fill=255, width=4 * S)          # arrow shaft
    dr.polygon([(10 * S, 28 * S), (18 * S, 21 * S), (18 * S, 35 * S)], fill=255)  # arrow head
    glyph = g.resize((234, 56), Image.LANCZOS)
    outline = glyph.filter(ImageFilter.MaxFilter(3))
    dark = Image.new("RGBA", im.size, (37, 97, 174, 255))
    white = Image.new("RGBA", im.size, (255, 255, 255, 255))
    im = Image.composite(dark, im, outline)
    im = Image.composite(white, im, glyph)
    return im, im.transpose(Image.FLIP_TOP_BOTTOM).tobytes()


def common_menu_icons():
    """ui/common, patched in place (not a never-cached screen): two header menu icons for the menu
    entries the client patch adds (tools/patch_client.py, HeaderMenuPopupTask.s_MenuDataArray grown
    from 11 to 13). The client has no string literal for new icon names, so the patch builds their
    paths from literals the menu already loads, on the other base path (ASSET_DATA_BASE_PATH
    'ui/common/header' instead of MENU_ASSET_DATA_BASE_PATH 'ui/common/header/menu'):
      ui/common/header/menu_m_help    -> the cached menu_m_code (transfer code, never used in v1.23.0)
      ui/common/header/menu_m_profile -> a new 'back to title' icon drawn from menu_m_help."""
    from PIL import Image
    c = Clone("ui/common.assetbundle")
    ab = next(p for p in c.obj if c.kind(p) == "AssetBundle")
    cont = {}
    for k, v in c.t(ab)["m_Container"]:
        cont.setdefault(k, {})[c.kind(v["asset"]["m_PathID"])] = v["asset"]["m_PathID"]
    base = PREFAB_ROOT + "ui/common/header/menu/"
    code, helpk = cont[base + "menu_m_code.png"], cont[base + "menu_m_help.png"]
    tex = copy.deepcopy(c.t(helpk["Texture2D"]))
    src = c.obj[helpk["Texture2D"]].read().image  # decoded from the cached bundle itself
    preview, raw = title_icon(src)
    os.makedirs(os.path.join(OUT, "preview"), exist_ok=True)
    preview.save(os.path.join(OUT, "preview", "menu_m_title.png"))
    assert tex["m_TextureFormat"] == 4 and len(raw) == tex["m_CompleteImageSize"], "RGBA32 234x56 expected"
    tex.update({"m_Name": "menu_m_title", "image data": raw, "m_MipCount": 1,
                "m_StreamData": {"offset": 0, "size": 0, "path": ""}})
    t = c._add(helpk["Texture2D"], tex)
    spr = copy.deepcopy(c.t(helpk["Sprite"]))
    spr["m_Name"] = "menu_m_title"
    spr["m_RD"]["texture"] = {"m_FileID": 0, "m_PathID": t}
    s = c._add(helpk["Sprite"], spr)
    return c.save_patched("ui/common.assetbundle", [
        ("ui/common/header/menu_m_help.png", [code["Texture2D"], code["Sprite"]]),
        ("ui/common/header/menu_m_profile.png", [t, s])])

# --- tutorial battles (prologue) -------------------------------------------------------------------
# The two training battles (TutorialStep 200 / 400) play guide adventures 1-6 and show full-screen
# masks ui/tutorial/tutorial_mask_00-02 (UITutorialManager.s_TutorialDataMap); none was ever cached.
# These are stand-ins: the original guide text and mask art are lost. Steps (TutorialStep names):
#   200 adv 1 | 201 mask 0, wait for enemy group 1 | 202 adv 2 | 203 mask 0, group 1 defeated
#   204 mask 0, group 2 arrives | 205 mask 1, TriggerSkillButton (unit 37's special skill, slot 1)
#   206 mask 0, battle clear | 207 adv 3 | 208 mask 0, battle end
#   400 mask 0, boss appearance | 401 adv 4 | 402 mask 0, boss special attack ends | 403 adv 5
#   404 mask 2, TriggerBurstButton (commander burst) | 405 mask 0, battle clear | 406 adv 6 | 407 mask 0
# A mask is one 1136x640 sprite on TutorialUIMaskView (cached in ui/common): MaskImage has an
# UIImageAlphaCanvasRaycastFilter, so taps pass only where the sprite's alpha is 0 (it reads the
# pixels: the texture must be readable). Mask 0 blocks every tap and shows nothing (alpha 1/255);
# masks 1 and 2 dim the screen and leave a hole over the button the battle waits for. Positions are
# BattleUIMainView's (ui/battle/common): unit cards from (86,444), 138x174, 9 apart; burst buttons
# BurstAll (1013,341), BurstOne (954,430), BurstHeal (1015,515), 140x140 (top-left origin).
# A missing mask bundle is retried forever (UIPartsLoadTask.setLoadRetry), so all three must exist.

MASK_W, MASK_H = 1136, 640
GOLD = (255, 204, 107, 255)


def game_font(name="FOT-UDKakugo_SmallPr6-B"):
    """A font from the player's own global.assetbundle, for text drawn into stand-in art."""
    import io
    env = UnityPy.load(os.path.join(CACHE, "global.assetbundle", DEPS["global.assetbundle"]["hash128"], "__data"))
    for o in env.objects:
        if o.type.name == "Font":
            t = o.read_typetree()
            if t["m_Name"] == name:
                data = t["m_FontData"]
                return io.BytesIO(bytes(data) if not isinstance(data, (bytes, bytearray)) else data)
    raise KeyError(name)


def mask_image(holes, caption, box, arrow):
    """holes: [("rect", (x0, y0, x1, y1)) | ("circle", (cx, cy, r))]; caption: two lines in a panel at
    box (x0, y0, x1, y1); arrow: ((x, y) tail, (x, y) tip). Top-left origin, 1136x640."""
    from PIL import Image, ImageDraw, ImageFont
    S = 2  # drawn at 2x, then down-sampled
    alpha = Image.new("L", (MASK_W * S, MASK_H * S), 150)
    ring = Image.new("L", alpha.size, 0)
    da, dr = ImageDraw.Draw(alpha), ImageDraw.Draw(ring)
    for kind, g in holes:
        if kind == "rect":
            x0, y0, x1, y1 = (v * S for v in g)
            dr.rounded_rectangle((x0 - 5 * S, y0 - 5 * S, x1 + 5 * S, y1 + 5 * S), 16 * S, fill=255)
        else:
            cx, cy, r = (v * S for v in g)
            dr.ellipse((cx - r - 5 * S, cy - r - 5 * S, cx + r + 5 * S, cy + r + 5 * S), fill=255)
    for kind, g in holes:
        if kind == "rect":
            x0, y0, x1, y1 = (v * S for v in g)
            dr.rounded_rectangle((x0, y0, x1, y1), 12 * S, fill=0)
            da.rounded_rectangle((x0, y0, x1, y1), 12 * S, fill=0)
        else:
            cx, cy, r = (v * S for v in g)
            dr.ellipse((cx - r, cy - r, cx + r, cy + r), fill=0)
            da.ellipse((cx - r, cy - r, cx + r, cy + r), fill=0)
    im = Image.new("RGBA", alpha.size, (0, 0, 0, 0))
    im.putalpha(alpha)
    im.paste(Image.new("RGBA", im.size, GOLD), (0, 0), ring)
    d = ImageDraw.Draw(im)
    # Caption panel: dark blue with a gold edge, two lines of white text.
    bx = tuple(v * S for v in box)
    d.rounded_rectangle(bx, 14 * S, fill=(18, 34, 70, 235), outline=GOLD, width=3 * S)
    # The basic layout engine: Pillow builds with raqm (Linux wheels) shape text differently from those without
    # (Windows wheels), and the masks must come out the same on every machine. Japanese needs no shaping.
    font = ImageFont.truetype(game_font(), 26 * S, layout_engine=ImageFont.Layout.BASIC)
    cy = (bx[1] + bx[3]) // 2
    for i, line in enumerate(caption):
        d.text(((bx[0] + bx[2]) // 2, cy + (i - (len(caption) - 1) / 2) * 36 * S), line, font=font,
               fill=(255, 255, 255, 255), anchor="mm", stroke_width=2 * S, stroke_fill=(10, 20, 45, 255))
    if arrow:
        (tx, ty), (hx, hy) = [(x * S, y * S) for x, y in arrow]
        import math
        a = math.atan2(hy - ty, hx - tx)
        head = 26 * S
        bx_, by_ = hx - head * math.cos(a), hy - head * math.sin(a)
        d.line((tx, ty, bx_, by_), fill=GOLD, width=10 * S)
        side = 18 * S
        d.polygon([(hx, hy), (bx_ + side * math.sin(a), by_ - side * math.cos(a)),
                   (bx_ - side * math.sin(a), by_ + side * math.cos(a))], fill=GOLD)
    return im.resize((MASK_W, MASK_H), Image.LANCZOS)


def tutorial_mask(index):
    from PIL import Image
    if index == 0:
        im = Image.new("RGBA", (MASK_W, MASK_H), (0, 0, 0, 1))  # invisible, blocks every tap
    elif index == 1:
        x0, y0 = 86, 444  # slot 1 (unit 37 in a new account's first party)
        im = mask_image([("rect", (x0 - 6, y0 - 6, x0 + 138 + 6, y0 + 174 + 6))],
                        ["天音のカードをタップして", "スキルを発動しよう！"], (60, 250, 470, 360),
                        ((160, 362), (160, 430)))
    else:
        im = mask_image([("circle", (1083, 411, 62)), ("circle", (1024, 500, 62)), ("circle", (1085, 585, 62))],
                        ["右下のボタンをタップして", "バーストを発動しよう！"], (500, 360, 900, 470),
                        ((902, 440), (950, 470)))
    # Fully transparent pixels must stay alpha 0 after resampling (the hole); anything else keeps its
    # alpha, so the dim area blocks taps.
    os.makedirs(os.path.join(OUT, "preview"), exist_ok=True)
    im.save(os.path.join(OUT, "preview", f"tutorial_mask_{index:02d}.png"))
    return im


def tutorial_mask_bundle(index):
    """ui/tutorial/tutorial_mask_NN (UITutorialFilePathUtility: bundle and data path
    'ui/tutorial/tutorial_mask_{0:D2}'). Template: a cached 1136x640 sprite bundle."""
    from PIL import Image
    c = Clone("ui/memories/background/record_background_default.assetbundle")
    tex = next(p for p in c.obj if c.kind(p) == "Texture2D")
    spr = next(p for p in c.obj if c.kind(p) == "Sprite")
    im = tutorial_mask(index)
    raw = im.transpose(Image.FLIP_TOP_BOTTOM).tobytes()
    name = f"tutorial_mask_{index:02d}"
    t = c.edit(tex)
    assert (t["m_Width"], t["m_Height"]) == (MASK_W, MASK_H)
    t.update({"m_Name": name, "m_TextureFormat": 4, "m_IsReadable": 1, "m_MipCount": 1,
              "m_CompleteImageSize": len(raw), "image data": raw,
              "m_StreamData": {"offset": 0, "size": 0, "path": ""}})
    c.edit(spr)["m_Name"] = name
    return c.save_assets(f"ui/tutorial/{name}.assetbundle", [(f"ui/tutorial/{name}.png", [tex, spr])])


def guide_script(lines):
    """An EVSC guide: 一姫 (character 48, as in prologue 92) over the battle, one READ_MESSAGE per line."""
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import evsc
    cmds = [("MESSAGE_WINDOW_DISP_SWITCH", [0]), ("OPEN_EPISODE", [10, 0]),
            ("CHARA_DISP_REGISTRATION", [48, 48, 1, 2, 0, 0]), ("DISP_EXECUTION", [1, 10, 1]),
            ("MESSAGE_WINDOW_DISP_SWITCH", [1])]
    for speaker, text in lines:
        cmds += [("TALK_BRIGHTNESS", [48 if speaker == "一姫" else 0, 0, 0]),
                 ("READ_MESSAGE", [speaker, text, 23, 0, 0]), ("WAIT_WORK", [7])]
    cmds += [("MESSAGE_WINDOW_DISP_SWITCH", [0]), ("TALK_BRIGHTNESS", [0, 0, 0]), ("CHARA_OUT", [48, 4, 1]),
             ("CHARA_DELETE", [48]), ("WAIT_WORK", [10]), ("CLOSE_EPISODE", [10, 0]), ("END", [])]
    data = evsc.encode(cmds)
    assert evsc.encode(evsc.parse(data)["commands"]) == data
    return data


# Stand-in guide lines (the originals are lost): 一姫 runs the training simulation (prologue 91-92).
GUIDES = {
    1: ("戦闘訓練フェイズ１の説明。", [
        ("一姫", "ログイン完了。ここは訓練用の仮想空間よ。"),
        ("一姫", "スピアーズのユニットは、敵を見つけると$n自分の判断で攻撃するわ。"),
        ("雄二", "俺は指揮に専念すればいいわけか。"),
        ("一姫", "そういうこと。まずは天音の動きを見ていて。")]),
    2: ("訓練用エネミーとの戦い方。", [
        ("一姫", "訓練用のダミーエネミーが来たわね。"),
        ("一姫", "ユニットは射程に入った敵を自動で攻撃するわ。$nカードの下のゲージがユニットのHPよ。"),
        ("一姫", "左上の残り時間がなくなる前に、$n全ての敵を倒しなさい。")]),
    3: ("フェイズ１クリア。スキルの使いどころ。", [
        ("一姫", "フェイズ１、クリア。上出来よ。"),
        ("一姫", "スキルは一度使うと、しばらくは$n次が使えないわ。使いどころを見極めてね。"),
        ("雄二", "了解だ。")]),
    4: ("フェイズ２、大型エネミーの出現。", [
        ("一姫", "フェイズ２の相手は大型の訓練用兵器、$n『Ar-Dra T』よ。"),
        ("一姫", "大型の敵は強力な攻撃を仕掛けてくるわ。$n気を抜かないで。")]),
    5: ("コマンダーバーストの説明。", [
        ("一姫", "なかなかの一撃ね……。$nユージ、ここはあなたの出番よ。"),
        ("一姫", "バーストは、指揮官のあなただけが使える切り札。$nゲージは満タンにしておいたわ。"),
        ("一姫", "右下のボタンをタップして発動しなさい。"),
        ("雄二", "わかった、やってみる。")]),
    6: ("戦闘訓練の全フェイズ終了。", [
        ("一姫", "戦闘訓練、全フェイズ終了。お疲れ様。"),
        ("一姫", "ユニットのスキルとバースト、$nこの二つが戦いの要よ。忘れないでね。")]),
}


def text_asset_bundle(src, name, path, asset_name, data):
    """A one-TextAsset bundle (adventure scripts and string tables) cloned from a cached one."""
    c = Clone(src)
    ta = next(p for p in c.obj if c.kind(p) == "TextAsset")
    t = c.edit(ta)
    t["m_Name"] = asset_name
    t["m_Script"] = data.decode("utf-8", "surrogateescape")
    entry = c.save_assets(name, [(path, [ta])])
    env = UnityPy.load(os.path.join(OUT, name, entry["hash128"], "__data"))
    got = next(o for o in env.objects if o.type.name == "TextAsset").read_typetree()["m_Script"]
    assert (got.encode("utf-8", "surrogateescape") if isinstance(got, str) else bytes(got)) == data
    return entry


def guide_adventure(n):
    """adventure/eventdata/eventdata000000N (AdventureTask, guide n of the tutorial battles)."""
    base = f"adventure/eventdata/eventdata{n:07d}.evsc"
    return text_asset_bundle("adventure/eventdata/eventdata0000092.evsc.assetbundle", base + ".assetbundle",
                             base + ".bytes", f"eventdata{n:07d}.evsc", guide_script(GUIDES[n][1]))


def guide_synopsis(n):
    """adventure/adv_str_data/adv_str_000000N (AdventureTask.startCommonResourceFileLoading loads it
    with every script). STRL1.00: count, then (id, byte offset of the text) per entry, then the texts."""
    import struct
    text = GUIDES[n][0].encode("utf-8") + b"\0"
    data = b"STRL1.00" + struct.pack("<III", 1, 0, 20) + text
    base = f"adventure/adv_str_data/adv_str_{n:07d}.strd"
    return text_asset_bundle("adventure/adv_str_data/adv_str_0000092.strd.assetbundle", base + ".assetbundle",
                             base + ".bytes", f"adv_str_{n:07d}.strd", data)


def boss_cutin_5001():
    """battle/cutin/boss/5001: Ar-Dra T's boss cut-in (BattleUIMainView.showBossCutinView, at the start of
    tutorial battle 2), never cached. Stand-in: Ar-Dra XF's (5002, the same model) with its magenta and red
    accents turned to Ar-Dra T's green (hue 108/255 in its battle sprite, ss/enemy/enemy5001), and its aura
    outline as is. Textures are written RGBA32 inline (the template's main art is ETC2 in a .resS)."""
    from PIL import Image, ImageChops
    c = Clone("battle/cutin/boss/5002.assetbundle")
    ab = next(p for p in c.obj if c.kind(p) == "AssetBundle")
    entries = {}
    for k, v in c.t(ab)["m_Container"]:
        entries.setdefault(k, []).append(v["asset"]["m_PathID"])
    out = []
    for key, pids in sorted(entries.items()):
        tex = next(p for p in pids if c.kind(p) == "Texture2D")
        spr = next(p for p in pids if c.kind(p) == "Sprite")
        im = c.obj[tex].read().image.convert("RGBA")
        name = c.t(tex)["m_Name"].replace("5002", "5001")
        if name.startswith("ful_bos"):
            h, sat, val = im.convert("RGB").convert("HSV").split()
            hue = h.point(lambda x: 255 if x >= 190 or x <= 12 else 0)
            sm = sat.point(lambda x: 0 if x < 40 else 255 if x >= 100 else (x - 40) * 255 // 60)
            m = ImageChops.multiply(hue, sm)
            rec = Image.merge("HSV", (Image.composite(Image.new("L", im.size, 108), h, m),
                                      Image.composite(sat.point(lambda x: x * 4 // 5), sat, m), val))
            rec = rec.convert("RGB").convert("RGBA")
            rec.putalpha(im.getchannel("A"))
            im = rec
            os.makedirs(os.path.join(OUT, "preview"), exist_ok=True)
            im.save(os.path.join(OUT, "preview", "ful_bos_5001.png"))
        raw = im.transpose(Image.FLIP_TOP_BOTTOM).tobytes()
        c.edit(tex).update({"m_Name": name, "m_TextureFormat": 4, "m_MipCount": 1, "m_CompleteImageSize": len(raw),
                            "image data": raw, "m_StreamData": {"offset": 0, "size": 0, "path": ""}})
        c.edit(spr)["m_Name"] = name
        out.append((key[len(PREFAB_ROOT):].replace("5002", "5001"), [tex, spr]))
    return c.save_assets("battle/cutin/boss/5001.assetbundle", out)


RECIPES = {
    "ui/item/top.assetbundle": item_top,
    "ui/partyedit/name_edit.assetbundle": party_name_edit,
    "ui/profile/user_name_edit.assetbundle": user_name_edit,
    "ui/profile/comment_edit.assetbundle": comment_edit,
    "ui/profile/usertitle_select.assetbundle": usertitle_select,
    "ui/partyedit/auto_edit.assetbundle": party_auto_edit,
    "ui/tanzo/recipe_sale.assetbundle": tanzo_recipe_sale,
    "ui/tanzo/popup/recipe_sale_confirm_popup.assetbundle": tanzo_recipe_sale_confirm,
    "ui/quest/event/ranking/popup/reward_list.assetbundle": ranking_reward_list,
    "ui/shop/ex_shop.assetbundle": ex_shop,
    "ui/passing_code.assetbundle": passing_code,
    "ui/title/transfer.assetbundle": title_transfer,
    "ui/help.assetbundle": help_list,
    "ui/common.assetbundle": common_menu_icons,
    "battle/cutin/boss/5001.assetbundle": boss_cutin_5001,
}
for _i in range(3):
    RECIPES[f"ui/tutorial/tutorial_mask_{_i:02d}.assetbundle"] = lambda i=_i: tutorial_mask_bundle(i)
for _n in GUIDES:
    RECIPES[f"adventure/eventdata/eventdata{_n:07d}.evsc.assetbundle"] = lambda n=_n: guide_adventure(n)
    RECIPES[f"adventure/adv_str_data/adv_str_{_n:07d}.strd.assetbundle"] = lambda n=_n: guide_synopsis(n)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("names", nargs="*")
    ap.add_argument("--list", action="store_true")
    a = ap.parse_args()
    if a.list:
        print("\n".join(RECIPES))
        return
    idx_path = os.path.join(OUT, "bundles.json")
    index = json.load(open(idx_path)) if os.path.exists(idx_path) else {}
    for name in a.names or RECIPES:
        if not name.endswith(".assetbundle"):
            name += ".assetbundle"
        entry = RECIPES[name]()
        old = index.get(name)
        if old and old["hash128"] != entry["hash128"]:
            old_dir = os.path.join(OUT, name, old["hash128"])
            if os.path.isdir(old_dir):
                os.remove(os.path.join(old_dir, "__data"))
                os.rmdir(old_dir)
        index[name] = entry
    os.makedirs(OUT, exist_ok=True)
    with open(idx_path, "w") as f:
        json.dump(dict(sorted(index.items())), f, indent=1, ensure_ascii=False)
        f.write("\n")
    print(f"{len(index)} rebuilt bundles in {idx_path}; now run tools/make_manifest.py and restart the server")


if __name__ == "__main__":
    sys.exit(main())
