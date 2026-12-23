package prepare

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"barcarolle-rev/internal/unity"
)

// Deps reads every bundle of the inventory for its dependencies and the name of its serialized file, into out.
// Of a bundle with several cached versions, the one Unity used last counts. Bundles already in out are kept, so
// an interrupted run goes on where it stopped.
func Deps(inventory, cache, out string, log io.Writer) error {
	var items []Item
	if err := readJSON(inventory, &items); err != nil {
		return err
	}
	chosen := newestVersions(items, cache)
	done := map[string]Bundle{}
	if err := readJSON(out, &done); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(log, "reading all bundles again (%s: %v)\n", out, err)
		done = map[string]Bundle{}
	}
	for n, v := range done {
		if chosen[n] != v.Hash || v.Error != "" || v.Deps == nil {
			delete(done, n)
		}
	}
	var todo []string
	for n := range chosen {
		if _, ok := done[n]; !ok {
			todo = append(todo, n)
		}
	}
	slices.Sort(todo)
	fmt.Fprintf(log, "%d bundles, %d done, %d to read\n", len(chosen), len(done), len(todo))

	type result struct {
		name string
		b    Bundle
	}
	jobs, results := make(chan string), make(chan result)
	var wg sync.WaitGroup
	for range min(4, runtime.NumCPU()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range jobs {
				results <- result{n, readBundle(cache, n, chosen[n])}
			}
		}()
	}
	go func() {
		for _, n := range todo {
			jobs <- n
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	var failed error // writing: the readers are drained all the same
	for i := 1; ; i++ {
		r, ok := <-results
		if !ok {
			break
		}
		done[r.name] = r.b
		if i%2000 == 0 && failed == nil {
			failed = writeJSON(out, done)
			fmt.Fprintf(log, "  %d/%d\n", i, len(todo))
		}
	}
	if failed != nil {
		return failed
	}
	if err := writeJSON(out, done); err != nil {
		return err
	}
	with, bad := 0, []string{}
	for n, v := range done {
		if len(v.Deps) > 0 {
			with++
		}
		if v.Error != "" {
			bad = append(bad, n)
		}
	}
	fmt.Fprintf(log, "wrote %s: %d bundles, %d with dependencies, %d errors\n", out, len(done), with, len(bad))
	slices.Sort(bad)
	for _, n := range bad[:min(20, len(bad))] {
		fmt.Fprintf(log, "  error: %s %s\n", n, done[n].Error)
	}
	return nil
}

// newestVersions picks a version of each bundle: the one with the latest time in its __info; the first by
// hash if that is the same.
func newestVersions(items []Item, cache string) map[string]string {
	items = slices.Clone(items)
	slices.SortFunc(items, func(a, b Item) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Hash, b.Hash)) })
	out := map[string]string{}
	for i := 0; i < len(items); {
		j := i + 1
		for j < len(items) && items[j].Name == items[i].Name {
			j++
		}
		best, when := items[i].Hash, int64(-1)
		if j > i+1 {
			for _, it := range items[i:j] {
				if t := infoTime(cache, it); t > when {
					best, when = it.Hash, t
				}
			}
		}
		out[items[i].Name] = best
		i = j
	}
	return out
}

// infoTime is when Unity last used a cached version (the second field of its __info), 0 if unknown.
func infoTime(cache string, it Item) int64 {
	b, err := os.ReadFile(filepath.Join(cache, filepath.FromSlash(it.Name), it.Hash, "__info"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	t, _ := strconv.ParseInt(f[1], 10, 64)
	return t
}

func readBundle(cache, name, hash string) Bundle {
	fail := func(err error) Bundle { return Bundle{Deps: []string{}, Error: err.Error(), Hash: hash} }
	f, err := os.Open(dataPath(cache, name, hash))
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	b, err := unity.Open(f, st.Size())
	if err != nil {
		return fail(err)
	}
	node, sf, err := b.SerializedFile()
	if err != nil {
		return fail(err)
	}
	o := sf.ByClass(unity.ClassAssetBundle)
	if o == nil {
		return fail(fmt.Errorf("no AssetBundle object"))
	}
	v, err := o.Value()
	if err != nil {
		return fail(err)
	}
	deps := []string{}
	list, _ := v["m_Dependencies"].([]any)
	for _, d := range list {
		s, ok := d.(string)
		if !ok {
			return fail(fmt.Errorf("m_Dependencies isn't a list of names"))
		}
		deps = append(deps, s)
	}
	own, ok := v["m_AssetBundleName"].(string)
	if !ok {
		return fail(fmt.Errorf("no m_AssetBundleName"))
	}
	return Bundle{Name: &own, CAB: &node.Name, Deps: deps, Hash: hash}
}
