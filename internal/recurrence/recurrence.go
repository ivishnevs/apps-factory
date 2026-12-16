// Package recurrence computes the occurrences of a schedule's recurrence (recurring-tasks): daily at HH:MM, weekly
// on given weekdays at HH:MM, or every N hours, all on the wall clock of a time zone (the company's).
//
// Every rule is a set of local times of day ("slots") on a set of weekdays. A slot's instant on a day is resolved
// deterministically across daylight-saving changes: a local time that occurs twice (the clock goes back) is the
// first of the two instants; a local time that does not exist (the clock jumps forward over it) is the instant of
// the jump (the first minute that exists after it). So a daily 09:00 rule fires at 09:00 local on both sides of a
// change, and a 02:30 rule fires once on every day, at 03:00 on the day the clock skips 02:00–03:00.
package recurrence

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Kinds of rules.
const (
	Daily  = "daily"
	Weekly = "weekly"
	Hourly = "hourly"
)

// Rule is a recurrence. At is HH:MM (24h) on the time zone's wall clock; for hourly it is the slot the hours are
// counted from (default 00:00), so every_hours 6 with at 09:30 fires at 03:30, 09:30, 15:30 and 21:30.
type Rule struct {
	Kind string `json:"kind"`
	At   string `json:"at,omitempty"`
	// Weekdays of a weekly rule: mon, tue, wed, thu, fri, sat, sun.
	Weekdays []string `json:"weekdays,omitempty"`
	// EveryHours of an hourly rule divides 24 (1, 2, 3, 4, 6, 8, 12 or 24), so every day has the same slots.
	EveryHours int `json:"every_hours,omitempty"`
}

var weekdayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Normalize returns r with its kind and weekdays lowercased, weekdays sorted Monday first without repeats, and the
// default at of an hourly rule.
func (r Rule) Normalize() Rule {
	r.Kind = strings.ToLower(strings.TrimSpace(r.Kind))
	r.At = strings.TrimSpace(r.At)
	if r.Kind == Hourly && r.At == "" {
		r.At = "00:00"
	}
	if len(r.Weekdays) > 0 {
		seen := map[string]bool{}
		days := []string{}
		for _, d := range r.Weekdays {
			d = strings.ToLower(strings.TrimSpace(d))
			if len(d) > 3 {
				d = d[:3]
			}
			if !seen[d] {
				seen[d] = true
				days = append(days, d)
			}
		}
		order := func(d string) int { return (slices.Index(weekdayNames, d) + 6) % 7 } // Monday first
		slices.SortFunc(days, func(a, b string) int { return order(a) - order(b) })
		r.Weekdays = days
	}
	return r
}

// Validate checks a normalized rule.
func (r Rule) Validate() error {
	switch r.Kind {
	case Daily, Weekly, Hourly:
	default:
		return fmt.Errorf("recurrence kind must be daily, weekly or hourly")
	}
	if _, err := clock(r.At); err != nil {
		return err
	}
	switch r.Kind {
	case Daily:
		if len(r.Weekdays) > 0 || r.EveryHours != 0 {
			return fmt.Errorf("a daily recurrence takes only at")
		}
	case Weekly:
		if len(r.Weekdays) == 0 || r.EveryHours != 0 {
			return fmt.Errorf("a weekly recurrence takes at and weekdays (mon..sun)")
		}
		for _, d := range r.Weekdays {
			if !slices.Contains(weekdayNames, d) {
				return fmt.Errorf("weekday %q: want mon, tue, wed, thu, fri, sat or sun", d)
			}
		}
	case Hourly:
		if len(r.Weekdays) > 0 {
			return fmt.Errorf("an hourly recurrence takes every_hours and optionally at")
		}
		if r.EveryHours < 1 || r.EveryHours > 24 || 24%r.EveryHours != 0 {
			return fmt.Errorf("every_hours must divide 24 (1, 2, 3, 4, 6, 8, 12 or 24)")
		}
	}
	return nil
}

// String describes the rule for people, e.g. "daily at 09:00", "weekly on mon, thu at 18:30", "every 6 hours from
// 00:00".
func (r Rule) String() string {
	switch r.Kind {
	case Daily:
		return "daily at " + r.At
	case Weekly:
		return "weekly on " + strings.Join(r.Weekdays, ", ") + " at " + r.At
	case Hourly:
		if r.EveryHours == 1 {
			return "every hour from " + r.At
		}
		return fmt.Sprintf("every %d hours from %s", r.EveryHours, r.At)
	}
	return r.Kind
}

// clock parses HH:MM into minutes after midnight.
func clock(at string) (int, error) {
	h, m, ok := strings.Cut(at, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || len(h) != 2 || len(m) != 2 || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("at %q: want HH:MM (24-hour, e.g. 09:00)", at)
	}
	return hh*60 + mm, nil
}

// slots are the rule's local times of day in minutes after midnight, ascending.
func (r Rule) slots() []int {
	at, _ := clock(r.At)
	if r.Kind != Hourly {
		return []int{at}
	}
	step := r.EveryHours * 60
	out := []int{}
	for m := at % step; m < 24*60; m += step {
		out = append(out, m)
	}
	return out
}

func (r Rule) on(day time.Weekday) bool {
	return r.Kind != Weekly || slices.Contains(r.Weekdays, weekdayNames[day])
}

// Resolve is the instant of the local time minute (after midnight) on the civil date y-m-d in loc: the first of two
// instants for a doubled local time, the instant of the jump for a skipped one.
func Resolve(y int, m time.Month, d, minute int, loc *time.Location) time.Time {
	wall := time.Date(y, m, d, minute/60, minute%60, 0, 0, time.UTC).Unix()
	var best int64
	found := false
	// The offsets in effect a day before and after cover a transition on this day.
	for _, probe := range []int64{wall - 86400, wall + 86400} {
		_, off := time.Unix(probe, 0).In(loc).Zone()
		u := wall - int64(off)
		lt := time.Unix(u, 0).In(loc)
		if lt.Year() == y && lt.Month() == m && lt.Day() == d && lt.Hour()*60+lt.Minute() == minute && (!found || u < best) {
			best, found = u, true
		}
	}
	if found {
		return time.Unix(best, 0).In(loc)
	}
	// Skipped by a jump forward: read with the offset before the jump it lies after the jump; the zone period it
	// falls in starts at the jump.
	_, before := time.Unix(wall-86400, 0).In(loc).Zone()
	start, _ := time.Unix(wall-int64(before), 0).In(loc).ZoneBounds()
	return start.In(loc)
}

// occurrences are the rule's instants on the civil days from-to (inclusive, offsets from t's local date), ascending.
func (r Rule) occurrences(t time.Time, loc *time.Location, from, to int) []time.Time {
	lt := t.In(loc)
	var out []time.Time
	for i := from; i <= to; i++ {
		day := time.Date(lt.Year(), lt.Month(), lt.Day()+i, 12, 0, 0, 0, time.UTC) // civil date arithmetic
		if !r.on(day.Weekday()) {
			continue
		}
		for _, s := range r.slots() {
			out = append(out, Resolve(day.Year(), day.Month(), day.Day(), s, loc))
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return slices.CompactFunc(out, func(a, b time.Time) bool { return a.Equal(b) })
}

// Next is the rule's first occurrence strictly after t.
func Next(r Rule, t time.Time, loc *time.Location) time.Time {
	for _, o := range r.occurrences(t, loc, -1, 8) {
		if o.After(t) {
			return o
		}
	}
	return time.Time{} // unreachable for a valid rule: every week has an occurrence
}

// Latest is the rule's last occurrence in (after, now]; ok is false when there is none. Catch-up after a gap takes
// only this one, never the occurrences before it.
func Latest(r Rule, after, now time.Time, loc *time.Location) (time.Time, bool) {
	os := r.occurrences(now, loc, -8, 1)
	for i := len(os) - 1; i >= 0; i-- {
		if os[i].After(now) {
			continue
		}
		if os[i].After(after) {
			return os[i], true
		}
		break
	}
	return time.Time{}, false
}
