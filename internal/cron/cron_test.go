package cron

import (
	"testing"
	"time"
)

func mustParse(t *testing.T, expr, tz string) *Schedule {
	t.Helper()
	s, err := Parse(expr, tz)
	if err != nil {
		t.Fatalf("Parse(%q, %q): %v", expr, tz, err)
	}
	return s
}

func TestNext(t *testing.T) {
	base := time.Date(2026, 11, 27, 10, 2, 30, 0, time.UTC)
	cases := []struct {
		expr, tz string
		want     time.Time
	}{
		{"*/5 * * * *", "", time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC)},
		{"0 * * * *", "", time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC)},
		{"@daily", "", time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)},
		{"30 9 * * mon-fri", "", time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)}, // 27th is a Friday, already past 09:30
		{"0 0 1 jan *", "", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"0 12 13 * 5", "", time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}, // dom OR dow: Friday matches
		{"0 0 * * 7", "", time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},    // 7 = Sunday
		{"5,10-12/2 * * * *", "", time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		got := mustParse(t, c.expr, c.tz).Next(base)
		if !got.Equal(c.want) {
			t.Errorf("%q: Next = %s, want %s", c.expr, got, c.want)
		}
	}
}

func TestNextIsStrictlyAfter(t *testing.T) {
	s := mustParse(t, "*/5 * * * *", "")
	at := time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC)
	if got := s.Next(at); !got.Equal(at.Add(5 * time.Minute)) {
		t.Fatalf("Next(%s) = %s", at, got)
	}
}

func TestTimeZone(t *testing.T) {
	// 09:00 in Shanghai (UTC+8, no DST) is 01:00 UTC.
	s := mustParse(t, "0 9 * * *", "Asia/Shanghai")
	got := s.Next(time.Date(2026, 11, 27, 2, 0, 0, 0, time.UTC))
	want := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got.UTC(), want)
	}
	// Half-hour offset zone: 09:00 in Kolkata (UTC+5:30) is 03:30 UTC.
	s = mustParse(t, "0 9 * * *", "Asia/Kolkata")
	got = s.Next(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC))
	if want := time.Date(2026, 11, 27, 3, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("Kolkata: got %s, want %s", got.UTC(), want)
	}
}

func TestDSTSpringForward(t *testing.T) {
	// New York skips 02:00-03:00 on 2026-03-08. An hourly job must keep
	// firing at the next real hours rather than stalling.
	s := mustParse(t, "0 * * * *", "America/New_York")
	loc := s.Location()
	at := time.Date(2026, 3, 8, 1, 30, 0, 0, loc)
	n1 := s.Next(at)
	n2 := s.Next(n1)
	if n1.Hour() != 3 || n2.Hour() != 4 {
		t.Fatalf("got %s then %s", n1, n2)
	}
}

func TestParseErrors(t *testing.T) {
	for _, expr := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "*/0 * * * *", "5-1 * * * *", "* * * foo *"} {
		if _, err := Parse(expr, ""); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", expr)
		}
	}
	if _, err := Parse("* * * * *", "Mars/Olympus"); err == nil {
		t.Error("unknown zone accepted")
	}
}

func TestImpossibleDate(t *testing.T) {
	s := mustParse(t, "0 0 30 2 *", "")
	if got := s.Next(time.Now()); !got.IsZero() {
		t.Fatalf("Feb 30 produced %s", got)
	}
}
