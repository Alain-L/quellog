package analysis

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Alain-L/quellog/parser"
)

// A fixed non-UTC zone so the tests lock the wall-clock-local alignment
// (a real CET log must bucket on its own clock, not UTC).
var testCET = time.FixedZone("CET", 3600)

func TestBucketStartFor(t *testing.T) {
	mk := func(h, m int) time.Time { return time.Date(2026, 2, 4, h, m, 0, 0, testCET) }
	cases := []struct {
		name         string
		t            time.Time
		interval     time.Duration
		wantH, wantM int
	}{
		{"1h floors to the hour", mk(9, 37), time.Hour, 9, 0},
		{"1h exact boundary", mk(9, 0), time.Hour, 9, 0},
		{"3h floors to 0/3/6/9", mk(10, 15), 3 * time.Hour, 9, 0},
		{"3h at 06:00", mk(6, 0), 3 * time.Hour, 6, 0},
		{"5m floors", mk(9, 47), 5 * time.Minute, 9, 45},
		{"1d floors to local midnight", mk(15, 21), 24 * time.Hour, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := bucketStartFor(c.t, c.interval)
			if got.Hour() != c.wantH || got.Minute() != c.wantM {
				t.Errorf("bucketStartFor(%s, %v) = %02d:%02d, want %02d:%02d",
					c.t.Format("15:04"), c.interval, got.Hour(), got.Minute(), c.wantH, c.wantM)
			}
			// The bucket start must stay on the input's local clock, not UTC.
			if _, off := got.Zone(); off != 3600 {
				t.Errorf("bucket start lost the +01:00 zone: offset=%d", off)
			}
		})
	}
}

func TestSplitLabel(t *testing.T) {
	d := time.Date(2026, 2, 4, 9, 0, 0, 0, testCET)
	if got := splitLabel(d, time.Hour); got != "2026-02-04 09:00" {
		t.Errorf("intraday label = %q, want %q", got, "2026-02-04 09:00")
	}
	if got := splitLabel(d, 24*time.Hour); got != "2026-02-04" {
		t.Errorf("daily label = %q, want %q", got, "2026-02-04")
	}
}

func TestAggregateMetricsBySplit(t *testing.T) {
	mk := func(h, m int) parser.LogEntry {
		return parser.NewLogEntry(time.Date(2026, 2, 4, h, m, 0, 0, testCET), "LOG:  statement: select 1", false)
	}
	entries := []parser.LogEntry{
		mk(8, 5), mk(8, 50), // 08:00 -> 2
		mk(9, 0), mk(9, 30), mk(9, 59), // 09:00 -> 3
		mk(11, 10), // 11:00 -> 1 (10:00 has none -> no bucket)
		parser.NewLogEntry(time.Time{}, "LOG:  no ts", false), // zero timestamp -> skipped
		// A pgBackRest entry has no PostgreSQL period: no 10:00 bucket.
		{Timestamp: time.Date(2026, 2, 4, 10, 15, 0, 0, testCET), Message: "INFO: backup command begin 2.55.1: --stanza=main", PID: "P00", FromPgBackRest: true},
	}
	in := make(chan []parser.LogEntry, 1)
	in <- entries
	close(in)

	buckets, err := AggregateMetricsBySplit(context.Background(), in, time.Hour)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := []struct {
		label string
		count int
	}{
		{"2026-02-04 08:00", 2},
		{"2026-02-04 09:00", 3},
		{"2026-02-04 11:00", 1},
	}
	if len(buckets) != len(want) {
		t.Fatalf("got %d buckets, want %d", len(buckets), len(want))
	}
	sum := 0
	for i, w := range want {
		if buckets[i].Label != w.label {
			t.Errorf("bucket %d label = %q, want %q", i, buckets[i].Label, w.label)
		}
		if got := buckets[i].Metrics.Global.Count; got != w.count {
			t.Errorf("bucket %q count = %d, want %d", w.label, got, w.count)
		}
		sum += buckets[i].Metrics.Global.Count
	}
	// Partition invariant: the per-period counts sum to the timestamped
	// entries (the zero-timestamp one is skipped, not double-counted).
	if sum != 6 {
		t.Errorf("sum of period counts = %d, want 6", sum)
	}
}

func TestAggregateMetricsBySplitOverflow(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, testCET)
	entries := make([]parser.LogEntry, 0, maxSplitBuckets+1)
	for i := 0; i <= maxSplitBuckets; i++ { // one more distinct hourly bucket than the cap
		entries = append(entries, parser.NewLogEntry(base.Add(time.Duration(i)*time.Hour), "LOG:  x", false))
	}
	in := make(chan []parser.LogEntry, 1)
	in <- entries
	close(in)

	if _, err := AggregateMetricsBySplit(context.Background(), in, time.Hour); err == nil {
		t.Fatalf("expected overflow error for >%d periods, got nil", maxSplitBuckets)
	}
}

// TestAggregateMetricsBySplitDayInTwoZones pins that a day written in two
// zones is one period, starting at its own midnight: the daylight saving day
// (CET then CEST, in a zone-aware location as on a machine in Paris, and as
// tzdata abbreviations on a machine in UTC) and a day whose log_timezone
// changes (UTC, then CET). Each used to give two periods with the same label,
// one of them under a midnight an hour off.
func TestAggregateMetricsBySplitDayInTwoZones(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip("no tzdata for Europe/Paris")
	}
	cet, cest := time.FixedZone("CET", 3600), time.FixedZone("CEST", 7200)
	day := 24 * time.Hour
	for name, c := range map[string]struct {
		times  []time.Time
		labels []string
		counts []int
		start  string
	}{
		"daylight saving day, machine in Paris": {
			times:  []time.Time{time.Date(2026, 3, 29, 1, 30, 0, 0, paris), time.Date(2026, 3, 29, 3, 30, 0, 0, paris), time.Date(2026, 3, 29, 23, 0, 0, 0, paris)},
			labels: []string{"2026-03-29"}, counts: []int{3}, start: "2026-03-29 00:00:00 CET",
		},
		"daylight saving day, machine in UTC": {
			times:  []time.Time{time.Date(2026, 3, 29, 1, 30, 0, 0, cet), time.Date(2026, 3, 29, 3, 30, 0, 0, cest), time.Date(2026, 3, 29, 23, 0, 0, 0, cest)},
			labels: []string{"2026-03-29"}, counts: []int{3}, start: "2026-03-29 00:00:00 CET",
		},
		"log_timezone from UTC to CET": {
			times:  []time.Time{time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 23, 10, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 30, 0, 0, cet)},
			labels: []string{"2026-12-09", "2026-12-10"}, counts: []int{2, 1}, start: "2026-12-09 00:00:00 UTC",
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := make(chan []parser.LogEntry, 1)
			var entries []parser.LogEntry
			for _, ts := range c.times {
				entries = append(entries, parser.NewLogEntry(ts, "LOG:  statement: select 1", false))
			}
			in <- entries
			close(in)
			buckets, err := AggregateMetricsBySplit(context.Background(), in, day)
			if err != nil {
				t.Fatal(err)
			}
			var labels []string
			var counts []int
			for _, b := range buckets {
				labels = append(labels, b.Label)
				counts = append(counts, b.Metrics.Global.Count)
			}
			if fmt.Sprint(labels) != fmt.Sprint(c.labels) || fmt.Sprint(counts) != fmt.Sprint(c.counts) {
				t.Fatalf("periods %v with %v entries, want %v with %v", labels, counts, c.labels, c.counts)
			}
			if got := buckets[0].Start.Format("2006-01-02 15:04:05 MST"); got != c.start {
				t.Errorf("first period starts %s, want %s", got, c.start)
			}
			s := buckets[0].Start
			if got, want := buckets[0].End.Format("2006-01-02 15:04:05"), time.Date(s.Year(), s.Month(), s.Day()+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05"); got != want {
				t.Errorf("first period ends %s, want %s", got, want)
			}
		})
	}
}
