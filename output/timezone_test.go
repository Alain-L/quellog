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
