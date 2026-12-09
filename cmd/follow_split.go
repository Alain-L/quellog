package cmd

import (
	"os"
	"time"

	"github.com/Alain-L/quellog/analysis"
	"github.com/Alain-L/quellog/output"
	"github.com/Alain-L/quellog/parser"
)

// splitFollow carries a --follow --split --last report from one cycle to the
// next. A period the log has moved past no longer changes: it is analyzed
// and compressed once, then kept. Each cycle reads again only the files that
// changed or may hold the running period, from the start of that period on,
// and analyzes that period alone. The periods the window overlaps are shown
// whole, the oldest one too.
type splitFollow struct {
	closed []keptPeriod
	open   time.Time           // start of the running period, zero before the first cycle
	files  map[string]fileMark // what each file held when last read
	read   map[string]fileMark // this cycle's reads, noted by observe
	begin  time.Time           // this cycle's window start (--last)
}

// keptPeriod is a period the log has moved past, compressed once.
type keptPeriod struct {
	start, end time.Time
	period     output.SplitPeriod
}

// fileMark is a file as last read: its size and modification time, and the
// time of its latest entry.
type fileMark struct {
	size int64
	mod  time.Time
	last time.Time
}

// splitState is set for the cycles of --follow --split --last (see
// executeParsing), nil otherwise.
var splitState *splitFollow

func newSplitFollow() *splitFollow {
	return &splitFollow{files: map[string]fileMark{}}
}

// filesToRead keeps the files to read this cycle: those that changed since
// their last read, and those whose latest entry falls in the running period.
// A file that has not changed and ends before it holds closed periods only.
func (s *splitFollow) filesToRead(files []string) []string {
	s.read = map[string]fileMark{}
	var keep []string
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			keep = append(keep, f) // let the read say what is wrong
			continue
		}
		m, seen := s.files[f]
		if seen && !s.open.IsZero() && m.size == st.Size() && m.mod.Equal(st.ModTime()) && !m.last.IsZero() && m.last.Before(s.open) {
			s.read[f] = m
			continue
		}
		s.read[f] = fileMark{size: st.Size(), mod: st.ModTime()}
		keep = append(keep, f)
	}
	return keep
}

// lowerBound notes this cycle's window start and returns where its entries
// start: the running period, or on the first cycle one period before the
// window, so that the oldest period the window overlaps comes whole.
func (s *splitFollow) lowerBound(begin time.Time, interval time.Duration) time.Time {
	s.begin = begin
	if s.open.IsZero() {
		return begin.Add(-interval)
	}
	return s.open
}

// observe forwards the parsed stream, noting the latest entry time of each
// file read. The files come one after the other, each behind a marker that
// names it (see parseFilesAsync).
func (s *splitFollow) observe(in <-chan []parser.LogEntry, out chan<- []parser.LogEntry) {
	current := ""
	for batch := range in {
		for i := range batch {
			e := &batch[i]
			if e.FromPgBackRest && e.PgBackRest != nil && e.Timestamp.IsZero() && e.PgBackRest.Source != "" && !e.PgBackRest.SourceIsMember {
				current = e.PgBackRest.Source
				continue
			}
			if m, ok := s.read[current]; ok && e.Timestamp.After(m.last) {
				m.last = e.Timestamp
				s.read[current] = m
			}
		}
		out <- batch
	}
	s.files = s.read
	close(out)
}

// periods puts this cycle's periods, from the running one on, after the kept
// ones, leaving out those that end before the window, and keeps all but the
// newest, the running one, for the next cycle. A period before the running
// one is a kept day read again in part: the file read again from the running
// period's start holds entries of that day written in another zone (UTC lines
// before a new log_timezone), and the kept one already holds them all.
func (s *splitFollow) periods(buckets []analysis.SplitBucket, fresh []output.SplitPeriod) []output.SplitPeriod {
	var kept []keptPeriod
	for _, k := range s.closed {
		if k.end.After(s.begin) {
			kept = append(kept, k)
		}
	}
	closed := len(kept)
	for i, b := range buckets {
		if !b.End.After(s.begin) || (!s.open.IsZero() && wallDay(b.Start).Before(wallDay(s.open))) {
			continue
		}
		kept = append(kept, keptPeriod{start: b.Start, end: b.End, period: fresh[i]})
		if i == len(buckets)-1 {
			s.open = b.Start
		} else {
			closed = len(kept)
		}
	}
	s.closed = kept[:closed]
	out := make([]output.SplitPeriod, len(kept))
	for i, k := range kept {
		out[i] = k.period
	}
	return out
}

// wallDay is t on its own wall clock, read as UTC, so that periods written in
// two zones compare by the day they show.
func wallDay(t time.Time) time.Time {
	return parser.WallClock(t).UTC()
}
