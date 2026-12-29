package server

import (
	"strings"
	"testing"

	"barcarolle-rev/internal/store"
)

func TestPresentText(t *testing.T) {
	s := &Server{cfg: Config{Translation: &Translation{PresentNames: map[string]string{
		"通常ログインボーナス": "Login Bonus", "ボスAを4分以内にクリア": "Boss A in 4m", "一": "Same", "二": "Same"}}}}
	for _, c := range []struct{ stored, ja, en string }{
		{"通常ログインボーナス 12日目の報酬です。", "", "Login Bonus: Day 12 Reward"},
		{"Login Bonus 3日目の報酬です。", "通常ログインボーナス 3日目の報酬です。", "Login Bonus: Day 3 Reward"}, // from before
		{"ほかのボーナス 3日目の報酬です。", "", "ほかのボーナス 3日目の報酬です。"},
		{"ボスAを4分以内にクリア", "", "Boss A in 4m"},
		{"Boss A in 4m", "ボスAを4分以内にクリア", "Boss A in 4m"},
		{"Same", "", "Same"},
		{"コアLv5の報酬です。", "", "Core Lv5 Reward"},
		{"料理Lv10の報酬です。", "", "Cooking Lv10 Reward"},
		{"料理図鑑30種達成の報酬です。", "", "Reward for 30 Recipes Discovered"},
		{"ボスバトル全体進行度報酬 (100勝)", "", "Boss Battle: Overall Progress Reward (100 wins)"},
		{"★5ユニット交換券 (追加分)", "", "★5 Unit Voucher (extra)"},
		{gachaBonusPresentDesc, "", "10x Gacha Bonus"},
		{"知らない文", "", "知らない文"},
		{"", "", ""},
	} {
		if c.ja == "" {
			c.ja = c.stored
		}
		s.lang.on = true
		if got := s.presentText(c.stored); got != c.en {
			t.Errorf("translated %q: %q, want %q", c.stored, got, c.en)
		}
		s.lang.on = false
		if got := s.presentText(c.stored); got != c.ja {
			t.Errorf("original %q: %q, want %q", c.stored, got, c.ja)
		}
		if got := (&Server{}).presentText(c.stored); got != c.stored {
			t.Errorf("without a translation %q: %q", c.stored, got)
		}
	}
	for _, d := range []string{rankingScorePresentDesc, rankingMedalPresentDesc, rankingOrderPresentDesc, raidStoryPresent,
		bossPresentDesc, gachaBonusPresentDesc, haremPresentDesc} {
		s.lang.on = true
		if got := s.presentText(d); got == d || strings.ContainsFunc(got, func(r rune) bool { return r >= 0x3000 }) {
			t.Errorf("%q: %q", d, got)
		}
	}
	r := store.Record{"description": "コアLv5の報酬です。", "rewardId": 1}
	if got := s.presentRecord(r); got["description"] != "Core Lv5 Reward" || got["rewardId"] != 1 || r["description"] != "コアLv5の報酬です。" {
		t.Errorf("record %v, stored %v", got, r)
	}
}
