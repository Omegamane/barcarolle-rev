package main

import (
	"testing"
	"time"

	"barcarolle-rev/internal/app"
)

func TestParseClock(t *testing.T) {
	now := time.Date(2026, 12, 24, 7, 58, 0, 0, jst)
	day := 24 * time.Hour
	for v, want := range map[string]time.Duration{
		"+50w": 350 * day, "+1d12h": 36 * time.Hour, "+1w2d3h4m": 9*day + 3*time.Hour + 4*time.Minute,
		"2026-12-25 04:58": 21 * time.Hour,
	} {
		if d, err := parseClock(v, now); err != nil || d != want {
			t.Errorf("%s: %v, %v; want %v", v, d, err, want)
		}
	}
	for _, v := range []string{"", "+", "50w", "-1d", "+1y", "+99999999999999999999w", "+1000000w", "2026-12-24 07:00", "2026-13-01 00:00"} {
		if d, err := parseClock(v, now); err == nil {
			t.Errorf("%q accepted: %v", v, d)
		}
	}
}

func TestClockKeepsOffRealData(t *testing.T) {
	for _, change := range []func(*app.Options){
		func(o *app.Options) { o.DB = app.Defaults().DB },
		func(o *app.Options) { o.CalendarPath = app.Defaults().CalendarPath },
		func(o *app.Options) { o.LogDir = app.Defaults().LogDir },
	} {
		o := app.Defaults()
		o.DB, o.CalendarPath, o.LogDir = "x/users.json", "x/calendar.json", "x/logs"
		change(&o)
		if _, err := setClock(&o, "+1d"); err == nil || o.Now != nil {
			t.Errorf("clock moved on real data: %+v", o)
		}
	}
	o := app.Defaults()
	o.DB, o.CalendarPath, o.LogDir = "x/users.json", "x/calendar.json", "x/logs"
	if _, err := setClock(&o, "+1d"); err != nil {
		t.Fatal(err)
	}
	if d := time.Until(o.Now()); d < 24*time.Hour-time.Minute || d > 24*time.Hour+time.Minute {
		t.Errorf("clock is %v ahead, want a day", d)
	}
}
