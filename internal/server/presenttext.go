package server

// The descriptions of presents. The server writes them itself, in Japanese, some around a name from a master table, and
// they stay in the player's data. With a translation they are kept in Japanese all the same and translated when they
// are sent out, so that the presents a player already has follow the language too.

import (
	"regexp"
	"strings"

	"barcarolle-rev/internal/store"
)

// presentTexts are the texts without a name from a table; $1 is a number.
var presentTexts = []struct {
	ja *regexp.Regexp
	en string
}{
	{whole(rankingScorePresentDesc), "Ranking Event: Score Reward"},
	{whole(rankingMedalPresentDesc), "Ranking Event: Daily Medal Reward"},
	{whole(rankingOrderPresentDesc), "Ranking Event: Rank Reward"},
	{whole(raidStoryPresent), "Raid Event: First-Time Reward"},
	{whole(bossPresentDesc), "Boss Battle: First Clear Reward"},
	{whole(gachaBonusPresentDesc), "10x Gacha Bonus"},
	{whole(haremPresentDesc), "Harem Episode Viewing Reward"},
	{regexp.MustCompile(`^ボスバトル全体進行度報酬 \((\d+)勝\)$`), "Boss Battle: Overall Progress Reward ($1 wins)"},
	{regexp.MustCompile(`^コアLv(\d+)の報酬です。$`), "Core Lv$1 Reward"},
	{regexp.MustCompile(`^料理Lv(\d+)の報酬です。$`), "Cooking Lv$1 Reward"},
	{regexp.MustCompile(`^料理図鑑(\d+)種達成の報酬です。$`), "Reward for $1 Recipes Discovered"},
	{regexp.MustCompile(`^★(\d)ユニット交換券 \(追加分\)$`), "★$1 Unit Voucher (extra)"},
}

// loginBonusText is a login bonus's name and the day.
var loginBonusText = regexp.MustCompile(`^(.+) (\d+)日目の報酬です。$`)

func whole(s string) *regexp.Regexp { return regexp.MustCompile("^" + regexp.QuoteMeta(s) + "$") }

// presentText returns a present's description in the language being served.
func (s *Server) presentText(desc string) string {
	tr := s.cfg.Translation
	if tr == nil {
		return desc
	}
	s.lang.mu.Lock()
	on := s.lang.on
	s.lang.mu.Unlock()
	if m := loginBonusText.FindStringSubmatch(desc); m != nil {
		ja := s.originalName(m[1])
		if en, ok := tr.PresentNames[ja]; on && ok {
			return en + ": Day " + m[2] + " Reward"
		}
		return ja + strings.TrimPrefix(desc, m[1])
	}
	ja := s.originalName(desc)
	if !on {
		return ja
	}
	if en, ok := tr.PresentNames[ja]; ok {
		return en
	}
	for _, t := range presentTexts {
		if t.ja.MatchString(ja) {
			return t.ja.ReplaceAllString(ja, t.en)
		}
	}
	return ja
}

// originalName is the Japanese name behind one that a master table has, translated or not. A translation that several
// names share stays.
func (s *Server) originalName(name string) string {
	tr := s.cfg.Translation
	if tr == nil || tr.PresentNames[name] != "" {
		return name
	}
	orig := ""
	for ja, en := range tr.PresentNames {
		if en == name {
			if orig != "" {
				return name
			}
			orig = ja
		}
	}
	if orig == "" {
		return name
	}
	return orig
}

// presentRecord is a present, or one in the history, as it is sent to the game.
func (s *Server) presentRecord(r store.Record) store.Record {
	desc, _ := r["description"].(string)
	text := s.presentText(desc)
	if text == desc {
		return r
	}
	c := make(store.Record, len(r))
	for k, v := range r {
		c[k] = v
	}
	c["description"] = text
	return c
}
