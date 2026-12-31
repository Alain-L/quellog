package output

import (
	"testing"
	"time"
)

// TestLogTimezone pins the zone the report shows next to its times: as the
// log writes it, a numeric one for an offset tzdata does not name, both
// names across a daylight saving change, nothing without entries.
func TestLogTimezone(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	nepal := time.FixedZone("", 5*3600+45*60)
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip("no tzdata for Europe/Paris")
	}
	for _, c := range []struct {
		first, last time.Time
		want        string
	}{
		{time.Date(2026, 12, 9, 10, 0, 0, 0, cet), time.Date(2026, 12, 9, 11, 0, 0, 0, cet), "CET"},
		{time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC), "UTC"},
		{time.Date(2026, 12, 9, 10, 0, 0, 0, nepal), time.Date(2026, 12, 9, 11, 0, 0, 0, nepal), "+0545"},
		{time.Date(2026, 3, 28, 12, 0, 0, 0, paris), time.Date(2026, 3, 29, 12, 0, 0, 0, paris), "CET/CEST"},
		{time.Time{}, time.Time{}, ""},
	} {
		if got := logTimezone(c.first, c.last); got != c.want {
			t.Errorf("logTimezone(%s, %s) = %q, want %q", c.first, c.last, got, c.want)
		}
	}
}

// TestSummaryBoundsOneZone pins that the summary's first and last times read
// in one zone, the last one's, when log_timezone changed in the window.
func TestSummaryBoundsOneZone(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	start, end := summaryBounds(time.Date(2026, 12, 9, 21, 27, 1, 0, time.UTC), time.Date(2026, 12, 10, 0, 26, 45, 0, cet))
	if got := start.Format("2006-01-02 15:04:05 MST"); got != "2026-12-09 22:27:01 CET" {
		t.Errorf("start %s, want 2026-12-09 22:27:01 CET", got)
	}
	if got := end.Format("2006-01-02 15:04:05 MST"); got != "2026-12-10 00:26:45 CET" {
		t.Errorf("end %s, want 2026-12-10 00:26:45 CET", got)
	}
}
