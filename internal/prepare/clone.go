package prepare

import (
	"cmp"
	"crypto/md5"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"barcarolle-rev/internal/unity"
)

// M is an object's fields, by name.
type M = unity.Map

// Class ids the recipes meet, by the name used for them here.
var classNames = map[int]string{1: "GameObject", 4: "Transform", 21: "Material", 28: "Texture2D", 49: "TextAsset",
	114: "MonoBehaviour", 115: "MonoScript", 128: "Font", 142: "AssetBundle", 213: "Sprite", 224: "RectTransform"}

// prefabRoot is the start of every asset's path in the game's bundles.
const prefabRoot = "assets/app/assetbundledatas/"

// rebuilder is where the recipes read bundles from and write them to.
type rebuilder struct {
	deps       map[string]Bundle
	cache, out string
	log        io.Writer
	cores      func() *coreMix   // learnCores, once
	dirs       map[string]string // bundles that aren't in cache but in this folder (translate.go)
}

// recipeError is what a recipe panics with when a template isn't as expected; Rebuild returns it.
type recipeError struct{ error }

func failf(format string, a ...any) { panic(recipeError{fmt.Errorf(format, a...)}) }

func check(err error) {
	if err != nil {
		panic(recipeError{err})
	}
}

// ref names a GameObject: its name (string) or its path id (int64).
type ref any

// clone is one cached bundle opened for editing. Its methods stop the recipe (failf) when something named
// isn't there exactly once.
type clone struct {
	r       *rebuilder
	src     string
	bundle  *unity.Bundle
	node    *unity.Node
	file    *unity.File
	order   []*unity.Object // in the order of the file, new ones last
	obj     map[int64]*unity.Object
	trees   map[int64]M
	dirty   map[int64]bool
	rng     *pyRandom
	added   []string // bundles this one now needs too
	input   *inputType
	builtin map[string]scriptType

	frame string // set by the recipes that start from global (openGlobal)
	msg   int64
}

type scriptType struct {
	script int64
	typ    *unity.Type
}

func (r *rebuilder) open(src string) *clone {
	d, ok := r.deps[src]
	if !ok {
		failf("the game files lack the bundle %s", src)
	}
	dir := r.cache
	if o, ok := r.dirs[src]; ok {
		dir = o
	}
	b, err := unity.OpenFile(dataPath(dir, src, d.Hash))
	check(err)
	c := &clone{r: r, src: src, bundle: b, obj: map[int64]*unity.Object{}, trees: map[int64]M{}, dirty: map[int64]bool{},
		rng: newPyRandom(src), builtin: map[string]scriptType{}}
	c.node, c.file, err = b.SerializedFile()
	check(err)
	c.order = c.file.Objects
	for _, o := range c.order {
		c.obj[o.PathID] = o
	}
	return c
}

// ---------------------------------------------------------------------------- values

func pp(id int64) M               { return M{"m_FileID": int64(0), "m_PathID": id} }
func ppExt(file, id int64) M      { return M{"m_FileID": file, "m_PathID": id} }
func xy(x, y float64) M           { return M{"x": x, "y": y} }
func rgba(r, g, b, a float64) M   { return M{"r": r, "g": g, "b": b, "a": a} }
func padding(l, r, t, b int) M    { return M{"m_Left": l, "m_Right": r, "m_Top": t, "m_Bottom": b} }
func with(m M, k string, v any) M { m = maps.Clone(m); m[k] = v; return m }

func num(v any) int64 {
	n, ok := unity.Int(v)
	if !ok {
		failf("%T isn't a number", v)
	}
	return n
}

func sub(m M, name string) M {
	v, ok := m[name].(M)
	if !ok {
		failf("no field %s", name)
	}
	return v
}

func list(m M, name string) []any {
	v, ok := m[name].([]any)
	if !ok {
		failf("no list %s", name)
	}
	return v
}

func target(ptr any) int64 { return num(ptr.(M)["m_PathID"]) }

func deepCopy(v any) any {
	switch x := v.(type) {
	case M:
		m := make(M, len(x))
		for k, e := range x {
			m[k] = deepCopy(e)
		}
		return m
	case []any:
		l := make([]any, len(x))
		for i, e := range x {
			l[i] = deepCopy(e)
		}
		return l
	case unity.Pair:
		return unity.Pair{First: deepCopy(x.First), Second: deepCopy(x.Second)}
	}
	return v
}

// pointers collects every reference ({m_FileID, m_PathID}) of a value, in the order of its type tree.
// The recipes don't follow m_Father: it points up.
func pointers(t *unity.TypeNode, v any, father bool) (out []M) {
	var walk func(t *unity.TypeNode, v any)
	walk = func(t *unity.TypeNode, v any) {
		switch x := v.(type) {
		case M:
			if strings.HasPrefix(t.Type, "PPtr<") {
				out = append(out, x)
				return
			}
			for _, c := range t.Children {
				if father || c.Name != "m_Father" {
					walk(c, x[c.Name])
				}
			}
		case []any:
			for _, e := range x {
				walk(t.Children[0].Children[1], e)
			}
		case unity.Pair:
			walk(t.Children[0], x.First)
			walk(t.Children[1], x.Second)
		}
	}
	walk(t, v)
	return out
}

func (c *clone) pointers(id int64, father bool) []M {
	return pointers(c.obj[id].Type.Tree, c.t(id), father)
}

// ---------------------------------------------------------------------------- reading

// t is an object's fields. Change them only through edit.
func (c *clone) t(id int64) M {
	v, ok := c.trees[id]
	if !ok {
		o := c.obj[id]
		if o == nil {
			failf("%s: no object %d", c.src, id)
		}
		var err error
		v, err = o.Value()
		check(err)
		c.trees[id] = v
	}
	return v
}

func (c *clone) edit(id int64) M {
	c.dirty[id] = true
	return c.t(id)
}

func (c *clone) kind(id int64) string {
	o := c.obj[id]
	if o == nil {
		failf("%s: no object %d", c.src, id)
	}
	return classNames[o.Type.ClassID]
}

// class is a component's class name; a MonoBehaviour's is its script's.
func (c *clone) class(id int64) string {
	if c.kind(id) != "MonoBehaviour" {
		return c.kind(id)
	}
	s := sub(c.t(id), "m_Script")
	if num(s["m_FileID"]) != 0 {
		return ""
	}
	return c.t(target(s))["m_ClassName"].(string)
}

// first is the file's first object of a kind.
func (c *clone) first(kind string) int64 {
	for _, o := range c.order {
		if classNames[o.Type.ClassID] == kind {
			return o.PathID
		}
	}
	failf("%s: no %s", c.src, kind)
	return 0
}

// find looks a GameObject up by name, inside another one unless under is "".
func (c *clone) find(name ref, under string) int64 {
	n, ok := name.(string)
	if !ok {
		return name.(int64)
	}
	var hits []int64
	if under != "" {
		for _, g := range c.subtree(c.find(under, "")) {
			if c.t(g)["m_Name"] == n {
				hits = append(hits, g)
			}
		}
	} else {
		for _, o := range c.order {
			if o.Type.ClassID == 1 && c.t(o.PathID)["m_Name"] == n {
				hits = append(hits, o.PathID)
			}
		}
	}
	if len(hits) != 1 {
		failf("%s: GameObject %q (under %q): %d matches", c.src, n, under, len(hits))
	}
	return hits[0]
}

func (c *clone) components(g int64) (out []int64) {
	for _, e := range list(c.t(g), "m_Component") {
		out = append(out, target(e.(M)["component"]))
	}
	return
}

// comp is a GameObject's component of a class.
func (c *clone) comp(g int64, class string) int64 {
	var hits []int64
	for _, p := range c.components(g) {
		if c.class(p) == class {
			hits = append(hits, p)
		}
	}
	if len(hits) != 1 {
		failf("%s: %v: component %s: %d matches", c.src, c.t(g)["m_Name"], class, len(hits))
	}
	return hits[0]
}

// text is the fields of a GameObject's UIText, to be changed.
func (c *clone) text(g ref, under string) M { return c.edit(c.comp(c.find(g, under), "UIText")) }

// transform is a GameObject's RectTransform.
func (c *clone) transform(g int64) int64 {
	for _, p := range c.components(g) {
		if k := c.kind(p); k == "RectTransform" || k == "Transform" {
			return p
		}
	}
	failf("%s: %v has no transform", c.src, c.t(g)["m_Name"])
	return 0
}

func (c *clone) father(g int64) int64 { return target(c.t(c.transform(g))["m_Father"]) }

func (c *clone) children(g int64) (out []int64) {
	for _, e := range list(c.t(c.transform(g)), "m_Children") {
		out = append(out, target(c.t(target(e))["m_GameObject"]))
	}
	return
}

func (c *clone) subtree(g int64) []int64 {
	out := []int64{g}
	for _, ch := range c.children(g) {
		out = append(out, c.subtree(ch)...)
	}
	return out
}

// ---------------------------------------------------------------------------- editing

func (c *clone) rename(old ref, name, under string) { c.edit(c.find(old, under))["m_Name"] = name }

// detach takes a GameObject out of its parent's children.
func (c *clone) detach(rt, father int64) {
	d := c.edit(father)
	d["m_Children"] = slices.DeleteFunc(slices.Clone(list(d, "m_Children")), func(e any) bool { return target(e) == rt })
}

func (c *clone) remove(under string, names ...ref) {
	for _, n := range names {
		g := c.find(n, under)
		c.detach(c.transform(g), c.father(g))
	}
}

func (c *clone) clear(g int64) {
	for _, ch := range c.children(g) {
		c.remove("", ch)
	}
}

// makeRoot makes a child of parent a prefab root of its own.
func (c *clone) makeRoot(g, parent int64) {
	c.detach(c.transform(g), c.transform(parent))
	c.edit(c.transform(g))["m_Father"] = pp(0)
}

// reparent moves a GameObject with its children to the end of parent's children.
func (c *clone) reparent(name, parent ref, under string) {
	g, dst := c.find(name, under), c.transform(c.find(parent, ""))
	rt := c.transform(g)
	c.detach(rt, c.father(g))
	c.edit(rt)["m_Father"] = pp(dst)
	d := c.edit(dst)
	d["m_Children"] = append(list(d, "m_Children"), pp(rt))
}

// R sets a RectTransform's fields: pos, size, min, max (the anchors) and pivot.
type R map[string][2]float64

var rectFields = map[string]string{"pos": "m_AnchoredPosition", "size": "m_SizeDelta", "min": "m_AnchorMin",
	"max": "m_AnchorMax", "pivot": "m_Pivot"}

func (c *clone) rect(g ref, under string, r R) {
	d := c.edit(c.transform(c.find(g, under)))
	for k, v := range r {
		if rectFields[k] == "" {
			failf("rect: no field %q", k)
		}
		d[rectFields[k]] = xy(v[0], v[1])
	}
}

// centred, corner and full are the usual anchors; and adds the rest.
func anchored(minX, minY, maxX, maxY float64, pos, size [2]float64) R {
	return R{"min": {minX, minY}, "max": {maxX, maxY}, "pos": pos, "size": size}
}

func (r R) at(px, py float64) R { r["pivot"] = [2]float64{px, py}; return r }

func centre(pos, size [2]float64) R { return anchored(0.5, 0.5, 0.5, 0.5, pos, size).at(0.5, 0.5) }

// fill covers the parent, smaller by size.
func fill(size [2]float64) R { return anchored(0, 0, 1, 1, [2]float64{}, size).at(0.5, 0.5) }

func (c *clone) set(g ref, under, class string, fields M) {
	maps.Copy(c.edit(c.comp(c.find(g, under), class)), fields)
}

// moveComponent attaches a component of another prefab in the file to dst, in place of dst's component of
// the class replace.
func (c *clone) moveComponent(p, dst int64, replace string) {
	old := c.comp(dst, replace)
	d := c.edit(dst)
	l := slices.DeleteFunc(slices.Clone(list(d, "m_Component")), func(e any) bool { return target(e.(M)["component"]) == old })
	d["m_Component"] = append(l, M{"component": pp(p)})
	c.edit(p)["m_GameObject"] = pp(dst)
}

// ---------------------------------------------------------------------------- adding objects

func (c *clone) add(t *unity.Type, tree M) int64 {
	id := c.rng.int64()
	for id == 0 || c.obj[id] != nil {
		id = c.rng.int64()
	}
	o := &unity.Object{PathID: id, Type: t}
	c.obj[id], c.trees[id], c.dirty[id] = o, tree, true
	c.order = append(c.order, o)
	return id
}

// copyOf adds a copy of an object with some fields changed.
func (c *clone) copyOf(id int64, fields M) int64 {
	tree := deepCopy(c.t(id)).(M)
	maps.Copy(tree, fields)
	return c.add(c.obj[id].Type, tree)
}

// clone copies a GameObject with its children and components under parent; references inside the copied
// part point at the copies. It goes to place index among the children, -1 for the end.
func (c *clone) clone(name, parent ref, newName string, index int) int64 {
	src, dst := c.find(name, ""), c.transform(c.find(parent, ""))
	var olds []int64
	for _, g := range c.subtree(src) {
		olds = append(append(olds, g), c.components(g)...)
	}
	copies := map[int64]int64{}
	for _, p := range olds {
		copies[p] = c.copyOf(p, nil)
	}
	for _, p := range copies {
		for _, r := range c.pointers(p, true) {
			if n, ok := copies[target(r)]; ok && num(r["m_FileID"]) == 0 {
				r["m_PathID"] = n
			}
		}
	}
	rt := copies[c.transform(src)]
	c.t(rt)["m_Father"] = pp(dst)
	d := c.edit(dst)
	kids := list(d, "m_Children")
	if index < 0 {
		index = len(kids)
	}
	d["m_Children"] = slices.Insert(slices.Clone(kids), index, any(pp(rt)))
	if newName != "" {
		c.t(copies[src])["m_Name"] = newName
	}
	return copies[src]
}

// cloneRoot makes a second prefab root, a copy of the root src.
func (c *clone) cloneRoot(src, newName string) int64 {
	g := c.clone(src, src, newName, -1)
	c.makeRoot(g, c.find(src, ""))
	return g
}

// addScript adds a MonoScript and a MonoBehaviour type for it with the given type tree. Unity reads
// MonoBehaviours of bundles with type trees field by field by name, so fields left out keep their C# defaults.
func (c *clone) addScript(class, namespace, assembly string, tree *unity.TypeNode) scriptType {
	var names strings.Builder
	var walk func(n *unity.TypeNode)
	walk = func(n *unity.TypeNode) {
		fmt.Fprintf(&names, ", ('%s', '%s')", n.Type, n.Name)
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(tree)
	props := md5.Sum([]byte("[" + names.String()[2:] + "]"))
	hash := M{}
	for i, b := range props {
		hash[fmt.Sprintf("bytes[%d]", i)] = int(b)
	}
	ms := c.add(c.obj[c.first("MonoScript")].Type, M{"m_Name": class, "m_ExecutionOrder": 0, "m_PropertiesHash": hash,
		"m_ClassName": class, "m_Namespace": namespace, "m_AssemblyName": assembly})
	c.file.Scripts = append(c.file.Scripts, unity.Script{PathID: ms})
	t := *c.obj[c.first("MonoBehaviour")].Type
	t.ScriptIndex = len(c.file.Scripts) - 1
	t.ScriptID = md5.Sum([]byte(assembly + ":" + namespace + "." + class))
	t.OldHash, t.Deps, t.Tree = props, nil, tree
	c.file.Types = append(c.file.Types, &t)
	return scriptType{ms, &t}
}

// addMono attaches a new MonoBehaviour to a GameObject.
func (c *clone) addMono(g int64, st scriptType, fields M) int64 {
	tree := M{"m_GameObject": pp(g), "m_Enabled": 1, "m_Script": pp(st.script), "m_Name": ""}
	maps.Copy(tree, fields)
	id := c.add(st.typ, tree)
	c.attach(g, id)
	return id
}

func (c *clone) attach(g, component int64) {
	d := c.edit(g)
	d["m_Component"] = append(list(d, "m_Component"), M{"component": pp(component)})
}

// addCopy attaches a copy of the component like, with fields changed.
func (c *clone) addCopy(g, like int64, fields M) {
	c.attach(g, c.copyOf(like, with(fields, "m_GameObject", pp(g))))
}

// addExternal is the file id for objects of another bundle, which this one then depends on.
func (c *clone) addExternal(bundle string) int64 {
	cab := c.r.deps[bundle].CAB
	if cab == nil || *cab == "" {
		failf("the game files lack the bundle %s", bundle)
	}
	for i, e := range c.file.Externals {
		if strings.Contains(e.Path, *cab) {
			return int64(i + 1)
		}
	}
	var e unity.External
	if len(c.file.Externals) > 0 {
		e = c.file.Externals[0]
	}
	e.Path = "archive:/" + *cab + "/" + *cab
	c.file.Externals = append(c.file.Externals, e)
	c.added = append(c.added, bundle)
	return int64(len(c.file.Externals))
}

// typeOf is the type tree of a MonoBehaviour class in the file, and an object of it.
func (c *clone) typeOf(class string) (*unity.TypeNode, int64) {
	for _, o := range c.order {
		if o.Type.ClassID == unity.ClassMonoBehaviour && c.class(o.PathID) == class {
			return o.Type.Tree, o.PathID
		}
	}
	failf("%s: no %s", c.src, class)
	return nil, 0
}

func field(t *unity.TypeNode, name string) *unity.TypeNode {
	for _, ch := range t.Children {
		if ch.Name == name {
			return ch
		}
	}
	failf("type %s has no field %s", t.Type, name)
	return nil
}

// fieldLike is a copy of a type tree field under another name (its own children are shared: never changed).
func fieldLike(t *unity.TypeNode, name string) *unity.TypeNode {
	n := *t
	n.Name = name
	return &n
}

// upTo is a type tree cut off after the field last, with other fields added.
func upTo(t *unity.TypeNode, last string, fields ...*unity.TypeNode) *unity.TypeNode {
	n := *t
	n.Children = append(slices.Clone(t.Children[:slices.Index(t.Children, field(t, last))+1]), fields...)
	return &n
}

type inputType struct {
	scriptType
	button M // the fields of a UIButton
}

// inputField adds the type of GameFrame.UIInputField (: UnityEngine.UI.InputField : Selectable), which no
// cached bundle has. Its type tree is UIButton's header and Selectable fields, then InputField's serialized
// fields (names and types from the client's code; m_AsteriskChar and the three events are left out and keep
// their defaults).
func (c *clone) inputField() *inputType {
	if c.input != nil {
		return c.input
	}
	button, id := c.typeOf("UIButton")
	colors := field(button, "m_Colors")
	graphic, i, b := field(button, "m_TargetGraphic"), field(button, "m_Transition"), field(button, "m_Interactable")
	meta := func(t *unity.TypeNode, m uint32) *unity.TypeNode { t.MetaFlag = m; return t }
	col := field(colors, "m_NormalColor")
	label := fieldLike(graphic, "m_TextComponent")
	label.Type = "PPtr<$Text>"
	tree := upTo(button, "m_TargetGraphic", label, fieldLike(graphic, "m_Placeholder"),
		fieldLike(i, "m_ContentType"), fieldLike(i, "m_InputType"), fieldLike(i, "m_KeyboardType"), fieldLike(i, "m_LineType"),
		fieldLike(b, "m_HideMobileInput"), fieldLike(i, "m_CharacterValidation"), fieldLike(i, "m_CharacterLimit"),
		meta(fieldLike(col, "m_CaretColor"), 0), fieldLike(b, "m_CustomCaretColor"), meta(fieldLike(col, "m_SelectionColor"), 0),
		meta(fieldLike(field(button, "m_Name"), "m_Text"), 0x8000), fieldLike(field(colors, "m_ColorMultiplier"), "m_CaretBlinkRate"),
		fieldLike(i, "m_CaretWidth"), fieldLike(b, "m_ReadOnly"), fieldLike(b, "m_ShouldActivateOnSelect"))
	c.input = &inputType{c.addScript("UIInputField", "GameFrame", "Assembly-CSharp.dll", tree), c.t(id)}
	return c.input
}

// addInputField makes a GameObject with an Image an input field that shows two UIText children.
func (c *clone) addInputField(g, text, placeholder int64, limit, lineType int) M {
	t := c.inputField()
	image := c.comp(g, "Image")
	c.edit(image)["m_RaycastTarget"] = 1
	fields := M{"m_Transition": 0, "m_Interactable": 1, "m_TargetGraphic": pp(image),
		"m_TextComponent": pp(c.comp(text, "UIText")), "m_Placeholder": pp(c.comp(placeholder, "UIText")),
		"m_ContentType": 0, "m_InputType": 0, "m_KeyboardType": 0, "m_LineType": lineType,
		"m_HideMobileInput": 0, "m_CharacterValidation": 0, "m_CharacterLimit": limit,
		"m_CaretColor": rgba(0.196, 0.196, 0.196, 1), "m_CustomCaretColor": 0, "m_SelectionColor": rgba(0.659, 0.808, 1, 0.753),
		"m_Text": "", "m_CaretBlinkRate": 0.85, "m_CaretWidth": 1, "m_ReadOnly": 0, "m_ShouldActivateOnSelect": 1}
	for _, n := range []string{"m_Navigation", "m_Colors", "m_SpriteState", "m_AnimationTriggers"} {
		fields[n] = deepCopy(t.button[n])
	}
	return c.t(c.addMono(g, t.scriptType, fields))
}

// addBuiltin attaches a UnityEngine component the file has no type for, whose fields are all numbers.
func (c *clone) addBuiltin(g int64, class, namespace, assembly string, fields M, order ...string) {
	st, ok := c.builtin[class]
	if !ok {
		group, _ := c.typeOf("VerticalLayoutGroup")
		var nodes []*unity.TypeNode
		for _, n := range order {
			nodes = append(nodes, fieldLike(field(group, "m_ChildAlignment"), n))
		}
		st = c.addScript(class, namespace, assembly, upTo(group, "m_Name", nodes...))
		c.builtin[class] = st
	}
	c.addMono(g, st, fields)
}

// addToggleGroup gives a GameObject a ToggleGroup and joins the UIToggles to it; on is the one switched on in
// the prefab.
func (c *clone) addToggleGroup(g int64, toggles []int64, on int64) {
	toggle, _ := c.typeOf("UIToggle")
	st := c.addScript("ToggleGroup", "UnityEngine.UI", "UnityEngine.UI.dll",
		upTo(toggle, "m_Name", fieldLike(field(toggle, "m_IsOn"), "m_AllowSwitchOff")))
	group := c.addMono(g, st, M{"m_AllowSwitchOff": 0})
	for _, t := range toggles {
		c.set(t, "", "UIToggle", M{"m_Group": pp(group), "m_IsOn": t == on})
	}
}

// importObject copies an object of another cached bundle (such as a Sprite) into this file. Its references go
// out to that bundle or to that bundle's own dependencies, so nothing else is copied.
func (c *clone) importObject(bundle string, id int64, fields M) int64 {
	other := c.r.open(bundle)
	tree := deepCopy(other.t(id)).(M)
	st := other.obj[id].Type
	names := func(t *unity.TypeNode) (out []string) {
		for _, ch := range t.Children {
			out = append(out, ch.Name)
		}
		return
	}
	i := slices.IndexFunc(c.file.Types, func(t *unity.Type) bool {
		return t.ClassID == st.ClassID && t.ScriptIndex < 0 && slices.Equal(names(t.Tree), names(st.Tree))
	})
	if i < 0 {
		t := *st
		t.Deps = nil
		c.file.Types = append(c.file.Types, &t)
		i = len(c.file.Types) - 1
	}
	for _, r := range pointers(st.Tree, tree, true) {
		if target(r) == 0 {
			continue
		}
		dep := bundle
		if f := num(r["m_FileID"]); f != 0 {
			_, cab, _ := strings.Cut(strings.TrimPrefix(other.file.Externals[f-1].Path, "archive:/"), "/")
			dep = c.r.byCAB(cab)
		}
		r["m_FileID"] = c.addExternal(dep)
	}
	maps.Copy(tree, fields)
	return c.add(c.file.Types[i], tree)
}

func (r *rebuilder) byCAB(cab string) string {
	for n, b := range r.deps {
		if b.CAB != nil && *b.CAB == cab {
			return n
		}
	}
	failf("no bundle holds %s", cab)
	return ""
}

// externalize points the prefabs' references to sprites, textures, fonts and materials in the file at the
// template bundle itself, so no texture is copied. For templates that hold their own art, such as global.
func (c *clone) externalize(roots ...string) {
	fid := c.addExternal(c.src)
	art := func(id int64) bool {
		return slices.Contains([]string{"Sprite", "Texture2D", "Font", "Material"}, c.kind(id))
	}
	for _, root := range roots {
		for p := range c.reach(c.find(root, "")) {
			if art(p) {
				continue
			}
			for _, r := range c.pointers(p, true) {
				if num(r["m_FileID"]) == 0 && c.obj[target(r)] != nil && art(target(r)) {
					c.edit(p)
					r["m_FileID"] = fid
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------- writing

// reach is the objects in the file that an asset uses, itself included: GameObjects, components, and what those
// point at.
func (c *clone) reach(root int64) map[int64]bool {
	seen, todo := map[int64]bool{}, []int64{root}
	for len(todo) > 0 {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[p] || p == 0 {
			continue
		}
		seen[p] = true
		for _, r := range c.pointers(p, false) {
			if num(r["m_FileID"]) == 0 && c.obj[target(r)] != nil {
				todo = append(todo, target(r))
			}
		}
	}
	return seen
}

// asset is an entry of a bundle: its path under assetbundledatas and its objects (a prefab's root, or a
// Texture2D with its Sprite).
type asset struct {
	path string
	ids  []int64
}

func (c *clone) prefab(path, root string) asset { return asset{path, []int64{c.find(root, "")}} }

func contain(path string, start, size int, id int64) unity.Pair {
	return unity.Pair{First: prefabRoot + path, Second: M{"preloadIndex": start, "preloadSize": size, "asset": pp(id)}}
}

func sortContainer(l []any) {
	slices.SortStableFunc(l, func(a, b any) int {
		return cmp.Compare(a.(unity.Pair).First.(string), b.(unity.Pair).First.(string))
	})
}

// save writes a new bundle with the given assets and what they use. The template's .resS is dropped, so
// textures must hold their pixels themselves.
func (c *clone) save(name string, assets ...asset) Bundle {
	ab := c.first("AssetBundle")
	keep := map[int64]bool{ab: true}
	preload, container := []any{}, []any{}
	for _, a := range assets {
		used := map[int64]bool{}
		for _, id := range a.ids {
			if c.kind(id) == "GameObject" && c.father(id) != 0 {
				failf("%s: %v is not a prefab root", name, c.t(id)["m_Name"])
			}
			maps.Copy(used, c.reach(id))
		}
		maps.Copy(keep, used)
		start := len(preload)
		type key struct{ file, id int64 }
		var ext []key
		for _, p := range slices.Sorted(maps.Keys(used)) {
			preload = append(preload, pp(p))
			for _, r := range c.pointers(p, false) {
				if k := (key{num(r["m_FileID"]), target(r)}); k.file != 0 && !slices.Contains(ext, k) {
					ext = append(ext, k)
				}
			}
		}
		for _, k := range ext {
			preload = append(preload, ppExt(k.file, k.id))
		}
		for _, id := range a.ids {
			container = append(container, contain(a.path, start, len(preload)-start, id))
		}
	}
	sortContainer(container)
	maps.Copy(c.edit(ab), M{"m_Name": name, "m_AssetBundleName": name, "m_PreloadTable": preload, "m_Container": container})

	for p := range keep { // nothing kept may point at a dropped object
		for _, r := range c.pointers(p, false) {
			if num(r["m_FileID"]) == 0 && target(r) != 0 && !keep[target(r)] {
				failf("%s: %s %d points at dropped object %d", name, c.kind(p), p, target(r))
			}
		}
		if c.kind(p) == "Texture2D" && num(sub(c.t(p), "m_StreamData")["size"]) != 0 {
			failf("%s: texture %d has its pixels in the template's .resS", name, p)
		}
	}
	c.store(keep)
	c.dropUnusedTypes(name, keep)
	raw, err := c.file.Bytes()
	check(err)
	cab := cabName(name)
	c.bundle.Nodes = []*unity.Node{unity.NewNode(cab, c.node.Flags, raw)}
	return c.write(name, cab, fmt.Sprintf("%d objects, from %s", len(keep), c.src))
}

// store encodes the changed objects and leaves only those in keep.
func (c *clone) store(keep map[int64]bool) {
	c.file.Objects = nil
	for _, o := range c.order {
		if !keep[o.PathID] {
			continue
		}
		if c.dirty[o.PathID] {
			check(o.SetValue(c.trees[o.PathID]))
		}
		c.file.Objects = append(c.file.Objects, o)
	}
}

// dropUnusedTypes removes the types and script entries no kept object uses.
func (c *clone) dropUnusedTypes(name string, keep map[int64]bool) {
	used := map[*unity.Type]bool{}
	for _, o := range c.file.Objects {
		used[o.Type] = true
	}
	c.file.Types = slices.DeleteFunc(slices.Clone(c.file.Types), func(t *unity.Type) bool { return !used[t] })
	index := map[int]int{}
	var scripts []unity.Script
	for i, s := range c.file.Scripts {
		if slices.ContainsFunc(c.file.Types, func(t *unity.Type) bool { return t.ScriptIndex == i }) {
			if !keep[s.PathID] {
				failf("%s: the script of a kept type is dropped", name)
			}
			index[i] = len(scripts)
			scripts = append(scripts, s)
		}
	}
	for _, t := range c.file.Types {
		if t.ScriptIndex >= 0 {
			t.ScriptIndex = index[t.ScriptIndex]
		}
	}
	c.file.Scripts = scripts
}

// savePatched writes the bundle back under its own name and CAB (so other bundles' references still resolve,
// and its .resS stays) with assets added. The manifest and the server then prefer it to the cached one.
func (c *clone) savePatched(assets ...asset) Bundle {
	d := c.edit(c.first("AssetBundle"))
	preload, container := list(d, "m_PreloadTable"), slices.Clone(list(d, "m_Container"))
	for _, a := range assets {
		if slices.ContainsFunc(container, func(e any) bool { return e.(unity.Pair).First == prefabRoot+a.path }) {
			failf("%s is already in %s", a.path, c.src)
		}
		for _, id := range a.ids {
			container = append(container, contain(a.path, len(preload), len(a.ids), id))
		}
		for _, id := range a.ids {
			preload = append(preload, pp(id))
		}
	}
	sortContainer(container)
	d["m_PreloadTable"], d["m_Container"] = preload, container
	keep := map[int64]bool{}
	for p := range c.obj {
		keep[p] = true
	}
	c.store(keep)
	raw, err := c.file.Bytes()
	check(err)
	c.bundle.Nodes[slices.Index(c.bundle.Nodes, c.node)] = unity.NewNode(c.node.Name, c.node.Flags, raw)
	what := "changed in place"
	if len(assets) > 0 {
		what = fmt.Sprintf("%d assets added", len(assets))
	}
	return c.write(c.src, c.node.Name, what)
}

func (c *clone) write(name, cab, what string) Bundle {
	data, err := c.bundle.Bytes()
	check(err)
	hash := fmt.Sprintf("%x", md5.Sum(data))
	path := dataPath(c.r.out, name, hash)
	check(replaceFile(path, data))
	check(readBack(path))
	fmt.Fprintf(c.r.log, "  %s: %d bytes, %s\n", name, len(data), what)
	deps := append(slices.Clone(c.r.deps[c.src].Deps), c.added...)
	return Bundle{Name: &name, CAB: &cab, Deps: deps, Hash: hash, From: c.src}
}

// readBack checks a written bundle: every object decodes, every asset is there.
func readBack(path string) error {
	b, err := unity.OpenFile(path)
	if err != nil {
		return err
	}
	_, f, err := b.SerializedFile()
	if err != nil {
		return err
	}
	ids := map[int64]bool{}
	var container []any
	for _, o := range f.Objects {
		v, err := o.Value()
		if err != nil {
			return err
		}
		ids[o.PathID] = true
		if o.Type.ClassID == unity.ClassAssetBundle {
			container, _ = v["m_Container"].([]any)
		}
	}
	for _, e := range container {
		p := e.(unity.Pair)
		if id := target(p.Second.(M)["asset"]); !ids[id] {
			return fmt.Errorf("%v: object %d is missing", p.First, id)
		}
	}
	return nil
}

// removeOld deletes a rebuilt bundle's previous version (its folder holds only the file written above).
func (r *rebuilder) removeOld(name, hash string) {
	if len(hash) != 32 || strings.Trim(hash, "0123456789abcdef") != "" {
		return // never leave the folder because of a bad list
	}
	p := dataPath(r.out, name, hash)
	if os.Remove(p) == nil {
		os.Remove(filepath.Dir(p))
	}
}
