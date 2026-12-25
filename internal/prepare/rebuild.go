package prepare

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var lower = strings.ToLower

type recipe struct {
	template string // the cached bundle it starts from
	build    func(*clone) Bundle
}

// recipes has the rebuilt bundles, but for the core cards (coreRecipes).
var recipes = func() map[string]recipe {
	const present, sale = "ui/present.assetbundle", "ui/equip/sale.assetbundle"
	m := map[string]recipe{
		"ui/item/top.assetbundle":                              {present, itemTop},
		"ui/partyedit/name_edit.assetbundle":                   {present, partyNameEdit},
		"ui/profile/user_name_edit.assetbundle":                {present, userNameEdit},
		"ui/profile/comment_edit.assetbundle":                  {present, commentEdit},
		"ui/profile/usertitle_select.assetbundle":              {present, userTitleSelect},
		"ui/partyedit/auto_edit.assetbundle":                   {"ui/sort.assetbundle", partyAutoEdit},
		"ui/tanzo/recipe_sale.assetbundle":                     {sale, recipeSale},
		"ui/tanzo/popup/recipe_sale_confirm_popup.assetbundle": {sale, recipeSaleConfirm},
		"ui/quest/event/ranking/popup/reward_list.assetbundle": {sale, rankingRewardList},
		"ui/shop/ex_shop.assetbundle":                          {"ui/shop/limited_exchanges.assetbundle", exShop},
		"ui/passing_code.assetbundle":                          {"global.assetbundle", passingCode},
		"ui/title/transfer.assetbundle":                        {"global.assetbundle", titleTransfer},
		"ui/help.assetbundle":                                  {"ui/information.assetbundle", helpList},
	}
	m["ui/common.assetbundle"] = recipe{"ui/common.assetbundle", menuIcons}
	m["battle/cutin/boss/5001.assetbundle"] = recipe{"battle/cutin/boss/5002.assetbundle", bossCutin}
	for n := range 3 {
		m[fmt.Sprintf("ui/tutorial/tutorial_mask_%02d.assetbundle", n)] =
			recipe{"ui/memories/background/record_background_default.assetbundle", tutorialMask(n)}
	}
	for n := 1; n <= len(guides); n++ {
		m[fmt.Sprintf("adventure/eventdata/eventdata%07d.evsc.assetbundle", n)] =
			recipe{"adventure/eventdata/eventdata0000092.evsc.assetbundle", guideAdventure(n)}
		m[fmt.Sprintf("adventure/adv_str_data/adv_str_%07d.strd.assetbundle", n)] =
			recipe{"adventure/adv_str_data/adv_str_0000092.strd.assetbundle", guideSynopsis(n)}
	}
	return m
}()

// Rebuild makes the bundles the phone never downloaded (screens, tutorial guides and masks, a boss's cut-in, core cards)
// from parts of cached ones, into the folder out with their list bundles.json. Each gets a new CAB name:
// Unity refuses to load two bundles with the same one, and the template may be loaded at the same time.
// Rebuilt bundles are made of the game's files: never publish them.
func Rebuild(deps, cache, out string, log io.Writer) error {
	r := &rebuilder{cache: cache, out: out, log: &syncWriter{w: log}}
	if err := readJSON(deps, &r.deps); err != nil {
		return err
	}
	r.cores = sync.OnceValue(r.learnCores)
	recipes := maps.Clone(recipes)
	maps.Copy(recipes, r.coreRecipes())
	index := map[string]Bundle{}
	list := filepath.Join(out, "bundles.json")
	if err := readJSON(list, &index); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%s: %w", list, err)
	}
	for _, n := range missingCores { // the player's files may have got the original since
		if name := coreName(n.unit); r.has(name) {
			delete(index, name)
		}
	}
	names := slices.Sorted(maps.Keys(recipes))
	built, errs := make([]Bundle, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, min(4, runtime.NumCPU())) // each holds a template in memory
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			built[i], errs[i] = r.run(recipes[n])
		}()
	}
	wg.Wait()
	for i, n := range names {
		if errs[i] != nil && !isCore(n) {
			return fmt.Errorf("%s: %w", n, errs[i])
		}
	}
	var old []Bundle
	for i, n := range names {
		if errs[i] != nil { // only a picture: the rest works without it
			fmt.Fprintf(log, "left out %s: %v\n", n, errs[i])
			delete(index, n)
			continue
		}
		if o, ok := index[n]; ok && o.Hash != built[i].Hash {
			o.Name = &n
			old = append(old, o)
		}
		index[n] = built[i]
	}
	if err := writeJSON(list, index); err != nil {
		return err
	}
	for _, o := range old {
		r.removeOld(*o.Name, o.Hash)
	}
	fmt.Fprintf(log, "%d rebuilt bundles in %s\n", len(index), list)
	return nil
}

func (r *rebuilder) run(rc recipe) (b Bundle, err error) {
	err = attempt(func() { b = rc.build(r.open(rc.template)) })
	return
}

// attempt runs f and returns what it panics with as an error.
func attempt(f func()) (err error) {
	defer func() {
		switch x := recover().(type) {
		case nil:
		case recipeError:
			err = x.error
		default: // a field with another type than expected, and the like
			err = fmt.Errorf("the game files aren't as expected: %v", x)
		}
	}()
	f()
	return
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}
