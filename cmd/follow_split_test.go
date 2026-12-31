package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Alain-L/quellog/analysis"
	"github.com/Alain-L/quellog/output"
	"github.com/Alain-L/quellog/parser"
)

var splitDay = time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

// TestSplitFollowFilesToRead pins which files a --follow --split cycle reads
// again: all of them first; then those that changed, and those whose latest
// entry falls in the running period, which an unchanged file may hold too
// (hourly files of today).
func TestSplitFollowFilesToRead(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	yesterday, earlyToday, growing := write("y.log", "a\n"), write("t1.log", "b\n"), write("t2.log", "c\n")
	files := []string{yesterday, earlyToday, growing}

	s := newSplitFollow()
	if got := s.filesToRead(files); !slices.Equal(got, files) {
		t.Fatalf("first cycle reads %v, want every file", got)
	}
	last := map[string]time.Time{yesterday: splitDay.Add(-time.Hour), earlyToday: splitDay.Add(time.Hour), growing: splitDay.Add(2 * time.Hour)}
	for f, m := range s.read {
		m.last = last[f]
		s.read[f] = m
	}
	s.files, s.open = s.read, splitDay

	if err := os.WriteFile(growing, []byte("c\nd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := s.filesToRead(files); !slices.Equal(got, []string{earlyToday, growing}) {
		t.Errorf("next cycle reads %v, want today's files only", got)
	}
	if m := s.read[yesterday]; !m.last.Equal(last[yesterday]) {
		t.Errorf("the file left unread lost its mark: %+v", m)
	}
}

// TestSplitFollowObserve pins that each file's latest entry time is noted
// from the stream, the files coming one after the other behind their marker,
// an archive member's marker not switching file.
func TestSplitFollowObserve(t *testing.T) {
	s := newSplitFollow()
	s.read = map[string]fileMark{"a.log": {}, "b.tar": {}}
	entry := func(h int) parser.LogEntry {
		return parser.LogEntry{Timestamp: splitDay.Add(time.Duration(h) * time.Hour)}
	}
	in, out := make(chan []parser.LogEntry, 8), make(chan []parser.LogEntry, 8)
	in <- []parser.LogEntry{parser.PgBackRestSourceMarker("a.log", false), entry(3), entry(1)}
	in <- []parser.LogEntry{parser.PgBackRestSourceMarker("b.tar", false), parser.PgBackRestSourceMarker("member.log", true), entry(2), entry(5)}
	close(in)
	s.observe(in, out)
	if n := len(out); n != 2 {
		t.Errorf("%d batches forwarded, want 2", n)
	}
	for f, h := range map[string]int{"a.log": 3, "b.tar": 5} {
		if got := s.files[f].last; !got.Equal(splitDay.Add(time.Duration(h) * time.Hour)) {
			t.Errorf("%s latest entry %v, want %dh", f, got, h)
		}
	}
}

// TestSplitFollowStartsOverOnMissedEntries pins that the kept periods are
// dropped, and every file read again, after a cycle that read entries a
// kept period misses: those of a file that gave none at its last read
// (unreadable then), and those later than all the file held but dated
// before the running period (the log's clock went back). Entries read
// again, and new ones of the running period, leave the kept periods alone.
func TestSplitFollowStartsOverOnMissedEntries(t *testing.T) {
	entry := func(h int) parser.LogEntry {
		return parser.LogEntry{Timestamp: splitDay.Add(time.Duration(h) * time.Hour)}
	}
	back := parser.LogEntry{Timestamp: splitDay.Add(3 * time.Hour).In(time.FixedZone("", -4*3600))}
	for _, c := range []struct {
		name  string
		known time.Duration // latest entry of the file at its last read, 0 for none
		read  []parser.LogEntry
		stale bool
	}{
		{"file read for the first time, entries of yesterday", 0, []parser.LogEntry{entry(-2), entry(1)}, true},
		{"file read before, the same entries of yesterday again", time.Hour, []parser.LogEntry{entry(-2), entry(1)}, false},
		{"new entries of the running period", time.Hour, []parser.LogEntry{entry(1), entry(2)}, false},
		{"new entry shown at 23:00 of yesterday", time.Hour, []parser.LogEntry{entry(1), back}, true},
		{"entries older than the window", 0, []parser.LogEntry{entry(-30)}, false},
	} {
		s := newSplitFollow()
		s.open, s.begin = splitDay, splitDay.Add(-24*time.Hour)
		s.closed = []keptPeriod{{start: splitDay.Add(-24 * time.Hour), end: splitDay}}
		s.read = map[string]fileMark{"a.log": {}}
		if c.known != 0 {
			s.files["a.log"] = fileMark{last: splitDay.Add(c.known)}
		}
		in, out := make(chan []parser.LogEntry, 1), make(chan []parser.LogEntry, 1)
		in <- append([]parser.LogEntry{parser.PgBackRestSourceMarker("a.log", false)}, c.read...)
		close(in)
		s.observe(in, out)
		if s.stale != c.stale {
			t.Errorf("%s: stale = %v, want %v", c.name, s.stale, c.stale)
		}
		s.filesToRead(nil)
		if started := s.open.IsZero() && len(s.closed) == 0; started != c.stale {
			t.Errorf("%s: next cycle starts over = %v, want %v", c.name, started, c.stale)
		}
	}
}

// TestSplitFollowPeriods pins how a cycle's periods join the kept ones: the
// periods the window has left are dropped, a period the log has moved past
// is kept, the running one is computed again next cycle.
func TestSplitFollowPeriods(t *testing.T) {
	day := 24 * time.Hour
	bucket := func(d int) analysis.SplitBucket {
		start := splitDay.Add(time.Duration(d) * day)
		return analysis.SplitBucket{Label: start.Format("2006-01-02"), Start: start, End: start.Add(day)}
	}
	period := func(b analysis.SplitBucket) output.SplitPeriod { return output.SplitPeriod{Label: b.Label} }
	labels := func(ps []output.SplitPeriod) (l []string) {
		for _, p := range ps {
			l = append(l, p.Label)
		}
		return l
	}

	s := newSplitFollow()
	s.begin = splitDay.Add(-2*day + time.Hour) // the window starts during day -2
	first := []analysis.SplitBucket{bucket(-3), bucket(-2), bucket(-1), bucket(0)}
	got := labels(s.periods(first, []output.SplitPeriod{period(first[0]), period(first[1]), period(first[2]), period(first[3])}))
	if want := []string{"2026-12-07", "2026-12-08", "2026-12-09"}; !slices.Equal(got, want) {
		t.Errorf("first cycle periods %v, want %v", got, want)
	}
	if !s.open.Equal(splitDay) || len(s.closed) != 2 {
		t.Errorf("running period %v, %d kept, want today and 2 kept", s.open, len(s.closed))
	}

	// Past midnight: today closes, the window leaves day -2.
	s.begin = splitDay.Add(-day + 2*time.Hour)
	next := []analysis.SplitBucket{bucket(0), bucket(1)}
	got = labels(s.periods(next, []output.SplitPeriod{period(next[0]), period(next[1])}))
	if want := []string{"2026-12-08", "2026-12-09", "2026-12-10"}; !slices.Equal(got, want) {
		t.Errorf("next cycle periods %v, want %v", got, want)
	}
	if !s.open.Equal(splitDay.Add(day)) || len(s.closed) != 2 {
		t.Errorf("running period %v, %d kept, want tomorrow and 2 kept", s.open, len(s.closed))
	}
}

// TestSplitFollowPeriodsLeaveOutPartialRereads pins the case of a current
// file written in UTC, then in CET from 00:26: read again from the running
// day's midnight (CET, 23:00 UTC), it yields again the UTC lines of the day
// before, a part of a kept day. That part is left out, cycle after cycle,
// instead of piling up as more periods of the same day.
func TestSplitFollowPeriodsLeaveOutPartialRereads(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	bucket := func(start time.Time) analysis.SplitBucket {
		return analysis.SplitBucket{Label: start.Format("2006-01-02"), Start: start, End: start.Add(24 * time.Hour)}
	}
	period := func(b analysis.SplitBucket) output.SplitPeriod { return output.SplitPeriod{Label: b.Label} }
	yesterday, today := bucket(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)), bucket(time.Date(2026, 12, 10, 0, 0, 0, 0, cet))

	s := newSplitFollow()
	s.begin = time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
	s.periods([]analysis.SplitBucket{yesterday, today}, []output.SplitPeriod{period(yesterday), period(today)})
	for cycle := 0; cycle < 3; cycle++ {
		got := s.periods([]analysis.SplitBucket{yesterday, today}, []output.SplitPeriod{{Label: "2026-12-09 (part)"}, period(today)})
		if len(got) != 2 || got[0].Label != "2026-12-09" || got[1].Label != "2026-12-10" {
			t.Fatalf("cycle %d: periods %v, want the kept 2026-12-09 and today", cycle, got)
		}
	}
}
