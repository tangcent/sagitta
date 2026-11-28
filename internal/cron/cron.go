// Package cron parses standard five-field cron expressions and computes
// their next occurrence in a given time zone.
//
// Supported syntax per field: "*", "n", "a-b", "*/s", "a-b/s" and
// comma-separated lists of those. Month and day-of-week fields also accept
// three-letter English names. The macros @yearly, @monthly, @weekly, @daily
// and @hourly are accepted. As in Vixie cron, when both day-of-month and
// day-of-week are restricted, a day matches if either field matches.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed cron expression bound to a location.
type Schedule struct {
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
	loc                           *time.Location
}

type field struct {
	min, max int
	names    map[string]int
}

var (
	minuteField = field{0, 59, nil}
	hourField   = field{0, 23, nil}
	domField    = field{1, 31, nil}
	monthField  = field{1, 12, map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}}
	dowField = field{0, 7, map[string]int{
		"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	}}
)

var macros = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

// Parse parses expr and evaluates it in the named IANA time zone. An empty
// zone means UTC.
func Parse(expr, zone string) (*Schedule, error) {
	loc := time.UTC
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return nil, fmt.Errorf("unknown time zone %q", zone)
		}
		loc = l
	}
	expr = strings.TrimSpace(expr)
	if m, ok := macros[strings.ToLower(expr)]; ok {
		expr = m
	}
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron expression %q must have 5 fields (minute hour day-of-month month day-of-week)", expr)
	}
	s := &Schedule{loc: loc}
	var err error
	if s.minute, _, err = parseField(parts[0], minuteField); err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	if s.hour, _, err = parseField(parts[1], hourField); err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	if s.dom, s.domStar, err = parseField(parts[2], domField); err != nil {
		return nil, fmt.Errorf("day-of-month: %w", err)
	}
	if s.month, _, err = parseField(parts[3], monthField); err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	if s.dow, s.dowStar, err = parseField(parts[4], dowField); err != nil {
		return nil, fmt.Errorf("day-of-week: %w", err)
	}
	if s.dow&(1<<7) != 0 { // 7 is an alias for Sunday
		s.dow |= 1
	}
	return s, nil
}

func parseField(spec string, f field) (bits uint64, star bool, err error) {
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("empty list element in %q", spec)
		}
		rangePart, step := part, 1
		if i := strings.Index(part, "/"); i >= 0 {
			rangePart = part[:i]
			step, err = strconv.Atoi(part[i+1:])
			if err != nil || step <= 0 {
				return 0, false, fmt.Errorf("invalid step in %q", part)
			}
		}
		lo, hi := f.min, f.max
		switch {
		case rangePart == "*":
			if step == 1 {
				star = true
			}
		case strings.Contains(rangePart, "-"):
			ab := strings.SplitN(rangePart, "-", 2)
			if lo, err = f.value(ab[0]); err != nil {
				return 0, false, err
			}
			if hi, err = f.value(ab[1]); err != nil {
				return 0, false, err
			}
			if lo > hi {
				return 0, false, fmt.Errorf("range %q is backwards", rangePart)
			}
		default:
			if lo, err = f.value(rangePart); err != nil {
				return 0, false, err
			}
			hi = lo
			if step != 1 {
				hi = f.max
			}
		}
		for v := lo; v <= hi; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, star, nil
}

func (f field) value(s string) (int, error) {
	if v, ok := f.names[strings.ToLower(s)]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", s)
	}
	if v < f.min || v > f.max {
		return 0, fmt.Errorf("value %d out of range %d-%d", v, f.min, f.max)
	}
	return v, nil
}

// Location returns the time zone the schedule is evaluated in.
func (s *Schedule) Location() *time.Location { return s.loc }

func has(bits uint64, v int) bool { return bits&(1<<uint(v)) != 0 }

func (s *Schedule) dayMatches(t time.Time) bool {
	d, w := has(s.dom, t.Day()), has(s.dow, int(t.Weekday()))
	if s.domStar || s.dowStar {
		return d && w
	}
	return d || w
}

// Next returns the first occurrence strictly after t. It returns the zero
// time if none exists within five years (for example "0 0 30 2 *").
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.In(s.loc)
	t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, s.loc).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if !has(s.month, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.loc)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.loc)
			continue
		}
		if !has(s.hour, t.Hour()) {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, s.loc)
			if !next.After(t) { // DST fall-back can map back onto the same instant
				next = t.Add(time.Hour).Truncate(time.Minute)
			}
			t = next
			continue
		}
		if !has(s.minute, t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
