package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"barcarolle-rev/internal/app"
)

// The -clock flag (Phase 8, time-based checks): run the server at another time, so day, week and event
// changes can be seen in the game without waiting. The client follows: it sets its own clock from every
// API reply's X-Server-Time when they differ by 6 seconds or more, forwards or back
// (App.AppApiClient.Connection, 0xB0DE50), so the device's date stays as it is.
//
// It works on a copy of the player data only: times from the future (login days, daily resets, event
// progress) would spoil the real accounts. It is not in cmd/barcarolle on purpose.

var jst = time.FixedZone("JST", 9*3600)

var clockOffset = regexp.MustCompile(`^\+(?:(\d+)w)?(?:(\d+)d)?(?:(\d+)h)?(?:(\d+)m)?$`)

// parseClock returns how far ahead of now the clock flag puts the server: "+50w", "+1d12h" (weeks, days,
// hours, minutes), or a time in Japan, "2027-01-04 04:58", where the clock starts and then runs on.
func parseClock(v string, now time.Time) (time.Duration, error) {
	if m := clockOffset.FindStringSubmatch(v); m != nil && v != "+" {
		var d time.Duration
		for i, unit := range []time.Duration{7 * 24 * time.Hour, 24 * time.Hour, time.Hour, time.Minute} {
			if m[i+1] == "" {
				continue
			}
			n, err := strconv.Atoi(m[i+1])
			if err != nil || n > 1_000_000 {
				return 0, fmt.Errorf("-clock %q: too far", v)
			}
			d += time.Duration(n) * unit
		}
		return d, checkClock(v, d)
	}
	t, err := time.ParseInLocation("2006-01-02 15:04", v, jst)
	if err != nil {
		return 0, fmt.Errorf(`-clock %q: want an offset such as +50w or +1d12h, or a time in Japan such as "2027-01-04 04:58"`, v)
	}
	d := t.Sub(now)
	return d, checkClock(v, d)
}

func checkClock(v string, d time.Duration) error {
	if d < 0 {
		return fmt.Errorf("-clock %q is in the past: player data can't go back in time", v)
	}
	if d > 20*365*24*time.Hour {
		return fmt.Errorf("-clock %q: too far (20 years at most)", v)
	}
	return nil
}

// setClock moves o's clock, refusing to run on the real player data, calendar or logs (cmd/replay reads
// those, and works out the time zone from their clock).
func setClock(o *app.Options, v string) (time.Duration, error) {
	d := app.Defaults()
	if o.DB == d.DB || o.CalendarPath == d.CalendarPath || o.LogDir == d.LogDir {
		return 0, errors.New("-clock needs its own -db, -calendar and -log-dir (copy state/ first): it must not touch the real accounts")
	}
	off, err := parseClock(v, time.Now())
	if err != nil {
		return 0, err
	}
	o.Now = func() time.Time { return time.Now().Add(off) }
	return off, nil
}
