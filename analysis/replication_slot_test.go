package analysis

import (
	"testing"
	"time"

	"github.com/Alain-L/quellog/parser"
)

// TestReplicationSlotInvalidation pins the line PostgreSQL 13+ writes when a
// slot exceeds max_slot_wal_keep_size, from a real PostgreSQL 17 log (lab
// capture, slot "stale" left behind by a disconnected client): it counts as
// one invalidated slot, its DETAIL and HINT do not count again.
func TestReplicationSlotInvalidation(t *testing.T) {
	ts := time.Date(2026, 12, 6, 19, 41, 3, 362000000, time.UTC)
	prefix := "[129] 00000: db=,user=,app=,client= "
	entries := []parser.LogEntry{
		parser.NewLogEntry(ts, prefix+`LOG:  invalidating obsolete replication slot "stale"`, false),
		parser.NewLogEntry(ts, prefix+`DETAIL:  The slot's restart_lsn 0/7C2B20E0 exceeds the limit by 248831776 bytes.`, true),
		parser.NewLogEntry(ts, prefix+`HINT:  You might need to increase "max_slot_wal_keep_size".`, true),
	}
	m := runSingleReplication(entries)
	if got := m.Markers[replMarkerSlotInvalidated]; got != 1 {
		t.Errorf("invalidated slots = %d, want 1", got)
	}
}
