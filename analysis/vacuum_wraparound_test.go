package analysis

import (
	"testing"
	"time"

	"github.com/Alain-L/quellog/parser"
)

// TestVacuumAntiWraparoundForms pins the four autovacuum headers PostgreSQL
// writes. "to prevent wraparound" marks the forced anti-wraparound vacuum,
// aggressive or not: the plain form comes from a real PostgreSQL 17 log
// (samples/postgresql.log), on a table whose autovacuum_freeze_max_age was
// lowered.
func TestVacuumAntiWraparoundForms(t *testing.T) {
	base := time.Date(2026, 12, 7, 1, 17, 0, 0, time.UTC)
	msgs := []string{
		`[410] LOG:  automatic vacuum to prevent wraparound of table "shop.public.audit_log": index scans: 0`,
		`[8003] LOG:  automatic aggressive vacuum to prevent wraparound of table "appdb.public.billing": index scans: 1`,
		`[8004] LOG:  automatic aggressive vacuum of table "appdb.public.orders": index scans: 1`,
		`[8005] LOG:  automatic vacuum of table "appdb.public.users": index scans: 1`,
	}
	entries := make([]parser.LogEntry, 0, len(msgs))
	for i, msg := range msgs {
		entries = append(entries, parser.NewLogEntry(base.Add(time.Duration(i)*time.Second), msg, false))
	}
	m := vacuumRunSingle(entries)
	if m.VacuumCount != 4 {
		t.Errorf("VacuumCount = %d, want 4", m.VacuumCount)
	}
	if m.AggressiveVacuumCount != 2 {
		t.Errorf("AggressiveVacuumCount = %d, want 2", m.AggressiveVacuumCount)
	}
	if m.AntiWraparoundVacuumCount != 2 {
		t.Errorf("AntiWraparoundVacuumCount = %d, want 2", m.AntiWraparoundVacuumCount)
	}
}
