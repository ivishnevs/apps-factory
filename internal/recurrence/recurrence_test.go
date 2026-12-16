package recurrence

import (
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func valid(t *testing.T, r Rule) Rule {
	t.Helper()
	r = r.Normalize()
	if err := r.Validate(); err != nil {
		t.Fatal(r, err)
	}
	return r
}

// TestValidate: the three kinds and their refusals.
func TestValidate(t *testing.T) {
	for _, r := range []Rule{{Kind: "daily", At: "09:00"}, {Kind: "Weekly", At: "18:30", Weekdays: []string{"Friday", "mon"}}, {Kind: "hourly", EveryHours: 6}, {Kind: "hourly", EveryHours: 24, At: "23:59"}} {
		valid(t, r)
	}
	for _, r := range []Rule{{Kind: "monthly", At: "09:00"}, {Kind: "daily", At: "9:00"}, {Kind: "daily", At: "24:00"}, {Kind: "daily"}, {Kind: "daily", At: "09:00", EveryHours: 2},
		{Kind: "weekly", At: "09:00"}, {Kind: "weekly", At: "09:00", Weekdays: []string{"someday"}}, {Kind: "hourly", EveryHours: 5}, {Kind: "hourly", EveryHours: 0}, {Kind: "hourly", EveryHours: 48},
		{Kind: "hourly", EveryHours: 2, Weekdays: []string{"mon"}}} {
		if err := r.Normalize().Validate(); err == nil {
			t.Fatal("accepted", r)
		}
	}
	if r := valid(t, Rule{Kind: "weekly", At: "08:00", Weekdays: []string{"sun", "Mon", "mon", "wed"}}); len(r.Weekdays) != 3 || r.Weekdays[0] != "mon" || r.Weekdays[2] != "sun" || r.String() != "weekly on mon, wed, sun at 08:00" {
		t.Fatal(r, r.String())
	}
}

// TestDailyAcrossDST: a daily 09:00 rule fires at 09:00 local on both sides of the spring and autumn changes.
func TestDailyAcrossDST(t *testing.T) {
	for _, c := range []struct{ zone, spring, autumn string }{{"Europe/Warsaw", "2026-03-29", "2026-10-25"}, {"America/New_York", "2026-03-08", "2026-11-01"}} {
		loc := zone(t, c.zone)
		r := valid(t, Rule{Kind: Daily, At: "09:00"})
		for _, day := range []string{c.spring, c.autumn} {
			before := at(t, loc, day+" 00:00").AddDate(0, 0, -1)
			n1 := Next(r, before, loc)
			n2 := Next(r, n1, loc)
			for _, n := range []time.Time{n1, n2} {
				if l := n.In(loc); l.Hour() != 9 || l.Minute() != 0 {
					t.Fatal(c.zone, day, "not 09:00 local", l)
				}
			}
			if d := n2.Sub(n1); d == 24*time.Hour {
				t.Fatal(c.zone, day, "the change day lasted 24h", n1, n2)
			}
		}
	}
}

// TestSkippedAndDoubledLocalTimes: a skipped local time fires at the jump, a doubled one at its first instant, once.
func TestSkippedAndDoubledLocalTimes(t *testing.T) {
	ny := zone(t, "America/New_York")
	r := valid(t, Rule{Kind: Daily, At: "02:30"})
	// 2026-03-08: 02:00 EST jumps to 03:00 EDT (07:00 UTC).
	n := Next(r, at(t, ny, "2026-03-08 00:00"), ny)
	if !n.Equal(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) || n.In(ny).Format("15:04") != "03:00" {
		t.Fatal("skipped 02:30", n.UTC(), n.In(ny))
	}
	if n2 := Next(r, n, ny); n2.In(ny).Format("2006-01-02 15:04") != "2026-03-09 02:30" {
		t.Fatal("day after", n2.In(ny))
	}
	// 2026-11-01: 01:30 happens twice (EDT 05:30 UTC, EST 06:30 UTC): the first one, and only once.
	r = valid(t, Rule{Kind: Daily, At: "01:30"})
	n = Next(r, at(t, ny, "2026-11-01 00:00"), ny)
	if !n.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Fatal("doubled 01:30", n.UTC())
	}
	if n2 := Next(r, n, ny); n2.In(ny).Format("2006-01-02 15:04") != "2026-11-02 01:30" {
		t.Fatal("the second 01:30 fired", n2.UTC())
	}
	// Warsaw: 2026-03-29 02:00 CET jumps to 03:00 CEST (01:00 UTC); 2026-10-25 02:30 happens twice.
	waw := zone(t, "Europe/Warsaw")
	if n = Next(valid(t, Rule{Kind: Daily, At: "02:15"}), at(t, waw, "2026-03-29 00:00"), waw); !n.Equal(time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)) {
		t.Fatal("warsaw skipped", n.UTC())
	}
	if n = Next(valid(t, Rule{Kind: Daily, At: "02:30"}), at(t, waw, "2026-10-25 00:00"), waw); !n.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) {
		t.Fatal("warsaw doubled", n.UTC())
	}
}

// TestWeekly: only the given weekdays, at the local time, across a DST change.
func TestWeekly(t *testing.T) {
	waw := zone(t, "Europe/Warsaw")
	r := valid(t, Rule{Kind: Weekly, At: "18:30", Weekdays: []string{"mon", "thu"}})
	n := at(t, waw, "2026-10-20 00:00") // Tuesday
	want := []string{"2026-10-22 18:30 Thu", "2026-10-26 18:30 Mon", "2026-10-29 18:30 Thu", "2026-11-02 18:30 Mon"}
	for _, w := range want {
		n = Next(r, n, waw)
		if got := n.In(waw).Format("2006-01-02 15:04 Mon"); got != w {
			t.Fatal(got, "want", w)
		}
	}
}

// TestHourly: every N hours are wall-clock slots counted from at; DST days keep the same local slots.
func TestHourly(t *testing.T) {
	ny := zone(t, "America/New_York")
	r := valid(t, Rule{Kind: Hourly, EveryHours: 6, At: "09:30"})
	n := at(t, ny, "2026-03-07 22:00")
	var got []string
	for range 6 {
		n = Next(r, n, ny)
		got = append(got, n.In(ny).Format("01-02 15:04"))
	}
	want := []string{"03-08 03:30", "03-08 09:30", "03-08 15:30", "03-08 21:30", "03-09 03:30", "03-09 09:30"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got)
		}
	}
	// Every hour on the autumn change: 01:00 local fires once (the first one), so 24 slots on a 25-hour day.
	r = valid(t, Rule{Kind: Hourly, EveryHours: 1})
	n = at(t, ny, "2026-11-01 00:00").Add(-time.Second)
	count := 0
	for {
		n = Next(r, n, ny)
		if n.In(ny).Day() != 1 {
			break
		}
		count++
	}
	if count != 24 {
		t.Fatal("hourly slots on the autumn change day", count)
	}
}

// TestLatest: catch-up takes only the last missed occurrence, none when nothing was missed.
func TestLatest(t *testing.T) {
	waw := zone(t, "Europe/Warsaw")
	r := valid(t, Rule{Kind: Daily, At: "09:00"})
	after := at(t, waw, "2026-12-01 09:00")
	now := at(t, waw, "2026-12-05 10:00") // four occurrences missed
	l, ok := Latest(r, after, now, waw)
	if !ok || l.In(waw).Format("2006-01-02 15:04") != "2026-12-05 09:00" {
		t.Fatal(l, ok)
	}
	if _, ok = Latest(r, l, now, waw); ok {
		t.Fatal("fired twice")
	}
	if _, ok = Latest(r, after, at(t, waw, "2026-12-01 23:00"), waw); ok {
		t.Fatal("nothing missed yet")
	}
	// Exactly at the occurrence it is due.
	if l, ok = Latest(r, after, at(t, waw, "2026-12-02 09:00"), waw); !ok || l.In(waw).Day() != 2 {
		t.Fatal(l, ok)
	}
	// Weekly after a long gap: the last weekday occurrence before now.
	w := valid(t, Rule{Kind: Weekly, At: "07:00", Weekdays: []string{"wed"}})
	if l, ok = Latest(w, time.Unix(0, 0), at(t, waw, "2026-12-16 06:00"), waw); !ok || l.In(waw).Format("2006-01-02") != "2026-12-09" {
		t.Fatal(l, ok)
	}
}
