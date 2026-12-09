package quellog_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLastWindowWhateverTheZones pins --last 24h, the window of --follow,
// on a log written in another zone than the machine's: a container in UTC
// reading a log in Paris time, a server in Paris reading a log in UTC. The
// log holds an entry every 10 minutes for 30 hours up to now, 5 minutes off
// the window's edges: the last 24 hours hold 144 of them, from the 143rd
// newest to the newest, whatever the zones.
// The window used to slide by the zones' offset, losing its first hour or,
// worse in --follow, its last.
func TestLastWindowWhateverTheZones(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip("no tzdata for Europe/Paris")
	}
	now := time.Now()
	for _, logZone := range []*time.Location{time.UTC, paris} {
		var b strings.Builder
		at := func(k int) time.Time { return now.Add(-5*time.Minute - time.Duration(k)*10*time.Minute).In(logZone) }
		for k := 179; k >= 0; k-- {
			fmt.Fprintf(&b, "%s [42] LOG:  duration: 1.000 ms  statement: select %d\n", at(k).Format("2006-01-02 15:04:05.000 MST"), k)
		}
		first, last := at(143).Format(time.DateTime), at(0).Format(time.DateTime)
		path := filepath.Join(t.TempDir(), "postgresql.log")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		for machine, report := range runInZones(t, path, "--last", "24h") {
			summary := report["summary"].(map[string]any)
			if got := summary["total_logs"]; got != float64(144) || summary["start_date"] != first || summary["end_date"] != last {
				t.Errorf("log in %s, machine in %s: %v entries, %v -> %v; want 144, %s -> %s",
					logZone, machine, got, summary["start_date"], summary["end_date"], first, last)
			}
		}
	}
}
