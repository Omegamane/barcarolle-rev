package replay

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Diff is one record whose answer changed.
type Diff struct {
	N       int
	Src, EP string
	Changes []string // "path: old -> new", at most maxChanges
}

const maxChanges = 6

// Compare lists the records whose answers differ between a (golden) and b (current), in order.
func Compare(a, b []Result) []Diff {
	var out []Diff
	n := max(len(a), len(b))
	for i := 0; i < n; i++ {
		switch {
		case i >= len(a):
			out = append(out, Diff{N: i, Src: b[i].Src, EP: b[i].EP, Changes: []string{"only in the current run"}})
			continue
		case i >= len(b):
			out = append(out, Diff{N: i, Src: a[i].Src, EP: a[i].EP, Changes: []string{"only in the golden run"}})
			continue
		}
		x, y := a[i], b[i]
		var ch []string
		if x.Src != y.Src || x.EP != y.EP {
			ch = append(ch, fmt.Sprintf("record: %s %s -> %s %s (different logs: rerun with -update)", x.Src, x.EP, y.Src, y.EP))
		}
		if x.Skip != y.Skip {
			ch = append(ch, fmt.Sprintf("skip: %q -> %q", x.Skip, y.Skip))
		}
		if x.Status != y.Status {
			ch = append(ch, fmt.Sprintf("status: %d -> %d", x.Status, y.Status))
		}
		if x.Code != y.Code {
			ch = append(ch, fmt.Sprintf("X-Error-Code: %d -> %d", x.Code, y.Code))
		}
		if x.Hash != y.Hash {
			ch = append(ch, "reply bytes (hashed) changed")
		}
		if string(x.Data) != string(y.Data) {
			var u, v any
			json.Unmarshal(x.Data, &u)
			json.Unmarshal(y.Data, &v)
			ch = jsonDiff("", u, v, ch)
			if len(ch) == 0 { // same values, other key order
				ch = append(ch, "key order changed")
			}
		}
		if len(ch) > 0 {
			if len(ch) > maxChanges {
				ch = append(ch[:maxChanges], fmt.Sprintf("... (%d more)", len(ch)-maxChanges))
			}
			out = append(out, Diff{N: i, Src: y.Src, EP: y.EP, Changes: ch})
		}
	}
	return out
}

func short(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

func jsonDiff(path string, a, b any, out []string) []string {
	if len(out) > maxChanges {
		return out
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			break
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		ks := make([]string, 0, len(keys))
		for k := range keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			va, oka := x[k]
			vb, okb := y[k]
			switch {
			case !oka:
				out = append(out, fmt.Sprintf("%s.%s: added %s", path, k, short(vb)))
			case !okb:
				out = append(out, fmt.Sprintf("%s.%s: removed (was %s)", path, k, short(va)))
			default:
				out = jsonDiff(path+"."+k, va, vb, out)
			}
		}
		return out
	case []any:
		y, ok := b.([]any)
		if !ok {
			break
		}
		if len(x) != len(y) {
			out = append(out, fmt.Sprintf("%s: %d items -> %d", path, len(x), len(y)))
		}
		for i := 0; i < min(len(x), len(y)); i++ {
			out = jsonDiff(fmt.Sprintf("%s[%d]", path, i), x[i], y[i], out)
		}
		return out
	}
	if short(a) != short(b) || fmt.Sprint(a) != fmt.Sprint(b) {
		p := path
		if p == "" {
			p = "data"
		}
		out = append(out, fmt.Sprintf("%s: %s -> %s", p, short(a), short(b)))
	}
	return out
}

// Summary counts a run's records: replayed, skipped (by reason), and the endpoints whose error code
// differs from the one recorded (expected where the log relied on state the replay lacks).
func Summary(rs []Result) string {
	var b strings.Builder
	skips := map[string]int{}
	type key struct {
		ep       string
		rec, got int
	}
	codes := map[key]int{}
	replayed := 0
	for _, r := range rs {
		if r.Skip != "" {
			reason := r.Skip
			if strings.HasPrefix(reason, "owner ") {
				reason = "owner not created in the replay"
			}
			skips[reason]++
			continue
		}
		replayed++
		if r.Recorded >= 0 && r.Code != r.Recorded {
			codes[key{r.EP, r.Recorded, r.Code}]++
		}
	}
	fmt.Fprintf(&b, "%d records: %d replayed, %d skipped\n", len(rs), replayed, len(rs)-replayed)
	for _, k := range sortedKeys(skips) {
		fmt.Fprintf(&b, "  skipped %5d  %s\n", skips[k], k)
	}
	if len(codes) > 0 {
		ks := make([]key, 0, len(codes))
		for k := range codes {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool {
			if codes[ks[i]] != codes[ks[j]] {
				return codes[ks[i]] > codes[ks[j]]
			}
			return ks[i].ep < ks[j].ep
		})
		fmt.Fprintf(&b, "error codes unlike the log's (state the log relied on, or newer server code):\n")
		for _, k := range ks {
			fmt.Fprintf(&b, "  %5d  %-40s recorded %d, replayed %d\n", codes[k], k.ep, k.rec, k.got)
		}
	}
	return b.String()
}

func sortedKeys(m map[string]int) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
