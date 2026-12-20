package quellog_test

import (
	"fmt"
	"os"
	"os/exec"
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

// TestLastWindowWithoutZone pins --last on a log whose timestamps carry no
// zone, a BSD syslog line ("Dec 19 20:45:14"): they are the clock of the
// machine, so the last 2 hours of a log written every 10 minutes hold 12
// entries wherever the machine is.
// Read as UTC and compared as instants, they fell an hour in the future on
// a machine in Paris, and --last found no entry at all.
func TestLastWindowWithoutZone(t *testing.T) {
	for _, zone := range []string{"UTC", "Europe/Paris", "America/New_York"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skipf("no tzdata for %s", zone)
		}
		now := time.Now().In(loc)
		at := func(k int) time.Time { return now.Add(-5*time.Minute - time.Duration(k)*10*time.Minute) }
		if at(17).Year() != now.Year() {
			t.Skip("a syslog line has no year: the log would cross New Year")
		}
		var b strings.Builder
		for k := 17; k >= 0; k-- {
			fmt.Fprintf(&b, "%s db1 postgres[42]: [%d-1] LOG:  checkpoint starting: time\n", at(k).Format(time.Stamp), 18-k)
		}
		path := filepath.Join(t.TempDir(), "postgresql.log")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(harnessBinary, path, "--last", "2h", "--json")
		cmd.Env = append(os.Environ(), "TZ="+zone)
		stdout, stderr, err := runCmd(cmd)
		if err != nil {
			t.Fatalf("TZ=%s: %v\n%s", zone, err, stderr)
		}
		summary := mustJSON(t, []byte(stdout))["summary"].(map[string]any)
		first, last := at(11).Format(time.DateTime), at(0).Format(time.DateTime)
		if got := summary["total_logs"]; got != float64(12) || summary["start_date"] != first || summary["end_date"] != last {
			t.Errorf("machine in %s: %v entries, %v -> %v; want 12, %s -> %s",
				zone, got, summary["start_date"], summary["end_date"], first, last)
		}
	}
}
