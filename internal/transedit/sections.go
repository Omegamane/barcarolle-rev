// Package transedit is the translators' editor: a page on this computer that shows the game's texts from the
// player's own game files beside the translation, and saves the translation's text files (internal/translation).
// Those hold no original text, so they can be passed on; the page itself shows the game's text and can't.
//
// It has no machine translation, on purpose.
package transedit

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"barcarolle-rev/internal/prepare"
	"barcarolle-rev/internal/translation"
)

// Texts is where the editor gets the game's texts: *prepare.Source.
type Texts interface {
	Stories() []int
	Story(id int) ([]prepare.StoryText, error)
	Screens() []string
	UI(bundle string) ([]prepare.UIText, error)
	Fit(box prepare.Box, text string, messageSize int) (prepare.Fitted, error)
	StoryFont() ([]byte, error)
}

// entry is one text of the game.
type entry struct {
	key, hash string
	who       string // speaker, or the object of a screen
	text      string // the original
	box       prepare.Box
	size      int
	draft     string // a translation nobody has checked
}

// section is what one text file translates.
type section struct {
	id    string // speakers, story/1000101, master/Unit, ui/unit/detail
	group string
	name  string
	texts []entry
}

// path is the section's text file in a translation's folder.
func (s *section) path(dir string) string {
	kind, name, ok := strings.Cut(s.id, "/")
	if !ok {
		return filepath.Join(dir, kind+".tsv")
	}
	return filepath.Join(dir, kind, strings.ReplaceAll(name, "/", "+")+".tsv")
}

// find is the text a line of the file belongs to. Without a hash the key must be enough, which it isn't in a
// master table, where it is the column.
func (s *section) find(key, hash string) *entry {
	loose := hash == "" && !strings.HasPrefix(s.id, "master/")
	for i := range s.texts {
		if e := &s.texts[i]; e.key == key && (e.hash == hash || loose) {
			return e
		}
	}
	return nil
}

var japanese = regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]`)

// masterFields are the columns players read. Others hold names of files, or texts the game doesn't show.
var masterFields = map[string][]string{
	"AdviceMission": {"words"}, "Alias": {"name", "description", "guide"}, "ApPotion": {"name", "description", "guide"},
	"BoostItem": {"name", "description", "guide"}, "BossQuest": {"name"}, "BossQuestChallenge": {"name"}, "BoxGacha": {"name"},
	"BurstSkill": {"name"}, "CookingCharacter": {"commonMenuDescriptionAppending"}, "CookingEpisode": {"name"},
	"CookingMenu": {"name", "description"}, "CookingPlace": {"name", "description"}, "CookingResultReaction": {"words"},
	"CoreLevelSkill": {"name"}, "CoreLevelStatusKind": {"contents"}, "Enemy": {"name", "description"}, "Equipment": {"name"},
	"EquipmentSkill": {"name", "description"}, "EventUserIcon": {"name", "description", "guide"},
	"ExchangeItem": {"name", "description", "guide"}, "Expedition": {"name"}, "ForgingSkill": {"name", "description"},
	"Gacha":        {"name", "description"},
	"GachaCaution": {"description"}, "GachaItem": {"name"}, "GachaTicket": {"name", "description", "guide"},
	"Help": {"caption", "title"}, "Information": {"title"}, "InitialPresent": {"description"}, "ItemPack": {"name", "description"},
	"LoginBonus": {"name"}, "MainQuestChapter": {"name"}, "Mission": {"name", "description"}, "MyPageBackground": {"name"}, "Npc": {"name"},
	"OnmyoSkillGrowth": {"name", "description"}, "Passport": {"name", "description"}, "PaymentItem": {"name", "description"},
	"PotentialPowerKind": {"caption", "contents"}, "PotentialSkill": {"name"}, "RaidEventStory": {"name"}, "RankingEvent": {"name"},
	"RankingEventQuest": {"name"}, "Rune": {"name", "description", "guide"}, "ShopGoods": {"name"}, "ShopPeriod": {"name"},
	"SkillPowerCode": {"description"}, "SpecialQuest": {"name"}, "SubTutorialText": {"name", "message"}, "TowerQuest": {"name"},
	"Unit": {"crownName", "name", "phoneticName", "words"}, "UnitAutoSkill": {"name", "description"},
	"UnitCharacter": {"name", "shortName"}, "UnitLibraryVoice": {"words"}, "UnitPassiveSkill": {"name", "description"},
	"UnitSpecialSkill": {"name", "description"},
}

// Groups, in the order the page shows them.
const (
	groupTutorial = "Prologue and battle guides"
	groupNames    = "Names over the message box"
	groupCooking  = "Cooking episodes"
	groupOther    = "Other stories"
	groupMaster   = "Game terms"
	groupScreens  = "Screens"
)

const prologueExplicit = 93 // part 3 of the prologue; the other explicit scenes are unit episodes

type rowsFunc func(table string) ([]map[string]any, error)

func number(v any) int {
	n, _ := strconv.Atoi(fmt.Sprint(v))
	return n
}

// readStories reads every adventure, and the speakers of what it shows.
func readStories(src Texts, rows rowsFunc) ([]*section, error) {
	type place struct {
		group, name string
		order       int
	}
	at, unit := map[int]place{}, map[int]bool{prologueExplicit: true}
	put := func(id int, p place) {
		if _, ok := at[id]; !ok && id != 0 { // an event that came back has its stories twice
			p.order = len(at)
			at[id] = p
		}
	}
	for _, id := range []int{91, 92, 93, 94} {
		put(id, place{group: groupTutorial, name: fmt.Sprintf("Prologue, part %d", id-90)})
	}
	for id := 1; id <= 6; id++ {
		put(id, place{group: groupTutorial, name: fmt.Sprintf("Battle guide %d", id)})
	}
	var tables [5][]map[string]any
	for i, t := range []string{"MainQuestEpisode", "RaidEventStory", "CookingEpisode", "Unit", "Harem"} {
		var err error
		if tables[i], err = rows(t); err != nil {
			return nil, err
		}
	}
	for _, r := range tables[0] {
		put(number(r["openingAdventureId"]), place{group: fmt.Sprintf("Main story, chapter %d", number(r["mainQuestChapterId"])), name: fmt.Sprint(r["name"])})
	}
	for _, r := range tables[1] {
		put(number(r["openingAdventureId"]), place{group: fmt.Sprintf("Event %d", number(r["raidEventId"])), name: fmt.Sprint(r["name"])})
	}
	for _, r := range tables[2] {
		put(number(r["adventureId"]), place{group: groupCooking, name: fmt.Sprint(r["name"])})
	}
	type who struct{ name, title string }
	units := map[int]who{}
	for _, r := range tables[3] {
		units[number(r["unitId"])] = who{fmt.Sprint(r["name"]), fmt.Sprint(r["crownName"])}
	}
	harem := slices.Clone(tables[4])
	slices.SortStableFunc(harem, func(a, b map[string]any) int {
		x, y := number(a["unitId"]), number(b["unitId"])
		return cmp.Or(cmp.Compare(units[x].name, units[y].name), cmp.Compare(x, y), cmp.Compare(number(a["haremEpisodeId"]), number(b["haremEpisodeId"])))
	})
	for _, r := range harem {
		id, u := number(r["adventureId"]), units[number(r["unitId"])]
		unit[id] = true
		put(id, place{group: "Unit episodes, " + u.name, name: fmt.Sprintf("%s, episode %d", u.title, number(r["haremEpisodeId"]))})
	}
	ids := src.Stories()
	for _, id := range ids {
		put(id, place{group: groupOther, name: fmt.Sprintf("Story %d", id)})
	}
	slices.SortFunc(ids, func(a, b int) int { return cmp.Compare(at[a].order, at[b].order) })
	out := make([]*section, len(ids))
	err := parallel(len(ids), func(i int) error {
		id := ids[i]
		texts, err := src.Story(id)
		if err != nil {
			return fmt.Errorf("story %d: %w", id, err)
		}
		s := &section{id: fmt.Sprintf("story/%d", id), group: at[id].group, name: at[id].name}
		for _, x := range texts {
			if x.Text == "" {
				continue
			}
			e := entry{key: x.Key, hash: translation.Hash(x.Text), who: x.Speaker, text: strings.ReplaceAll(x.Text, "$n", "\n"), box: prepare.BoxMessage, size: x.Size}
			if x.Key == "synopsis" {
				e.box = prepare.BoxSynopsis
			} else if strings.Contains(x.Key, ".") {
				e.box = prepare.BoxChoice
			}
			s.texts = append(s.texts, e)
		}
		out[i] = s
		return nil
	})
	if err != nil {
		return nil, err
	}
	names := &section{id: "speakers", group: groupNames, name: "Speakers"}
	for _, s := range out {
		for _, e := range s.texts {
			if h := translation.Hash(e.who); e.who != "" && names.find(h, "") == nil {
				names.texts = append(names.texts, entry{key: h, hash: h, text: e.who, box: prepare.BoxSpeaker})
			}
		}
	}
	return append([]*section{names}, out...), nil
}

func readMaster(rows rowsFunc) (out []*section, err error) {
	tables := make([]string, 0, len(masterFields))
	for t := range masterFields {
		tables = append(tables, t)
	}
	slices.Sort(tables)
	for _, t := range tables {
		rs, err := rows(t)
		if err != nil {
			return nil, err
		}
		s := &section{id: "master/" + t, group: groupMaster, name: t}
		for _, f := range masterFields[t] {
			seen := map[string]bool{}
			for _, r := range rs {
				text, _ := r[f].(string)
				if seen[text] || !japanese.MatchString(text) {
					continue
				}
				seen[text] = true
				e := entry{key: f, hash: translation.Hash(text), who: f, text: text}
				if t == "MainQuestChapter" && f == "name" {
					e.box = prepare.BoxTitle
				}
				s.texts = append(s.texts, e)
			}
		}
		if len(s.texts) > 0 {
			out = append(out, s)
		}
	}
	return out, nil
}

// readScreens reads thousands of bundles, which takes seconds.
func readScreens(src Texts) ([]*section, error) {
	names := src.Screens()
	all := make([]*section, len(names))
	err := parallel(len(names), func(i int) error {
		texts, err := src.UI(names[i])
		if err != nil {
			return fmt.Errorf("%s: %w", names[i], err)
		}
		n := strings.TrimSuffix(names[i], ".assetbundle")
		s := &section{id: "ui/" + n, group: groupScreens, name: n}
		for _, x := range texts {
			if japanese.MatchString(x.Text) {
				s.texts = append(s.texts, entry{key: strconv.FormatInt(x.ID, 10), hash: translation.Hash(x.Text), who: x.Object, text: x.Text})
			}
		}
		if len(s.texts) > 0 {
			all[i] = s
		}
		return nil
	})
	return slices.DeleteFunc(all, func(s *section) bool { return s == nil }), err
}

// parallel calls f(0) to f(n-1), a few at a time, and returns the first error.
func parallel(n int, f func(i int) error) error {
	next, errs := make(chan int), make([]error, n)
	var wg sync.WaitGroup
	for range min(4, runtime.NumCPU()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				errs[i] = f(i)
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
