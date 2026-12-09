package parser

import (
	"strings"
	"testing"
	"time"
)

// slowParsePG reproduces the pre-fast-path behavior: layout-based
// time.Parse with the fractional layout first, then the plain one,
// both normalized. Used as the parity oracle.
func slowParsePG(ts string) (time.Time, bool) {
	t, err := parseTime("2006-01-02 15:04:05.999 MST", ts)
	if err != nil {
		t, err = parseTime("2006-01-02 15:04:05 MST", ts)
		if err != nil {
			return time.Time{}, false
		}
	}
	return t, true
}

// TestFastParsePGTimestamp_ParityWithTimeParse feeds the fast path and
// the layout-based slow path the same canonical PG timestamps and
// requires identical instants and rendered zones. Covers: no fraction,
// millisecond fraction, UTC/GMT, an abbreviation of the zone table, an
// unknown one (folded to UTC by normalizeZone on both paths), and both
// generic instantiations
// (string and []byte).
func TestFastParsePGTimestamp_ParityWithTimeParse(t *testing.T) {
	cases := []string{
		"2026-02-13 12:11:59.123 UTC",
		"2026-02-13 12:11:59 UTC",
		"2025-12-31 23:59:60 GMT", // leap second — rejected by both paths
		"2026-07-14 08:00:01.7 UTC",
		"2026-01-02 03:04:05.999 KST", // abbrev of the table → its own offset
		"2026-01-02 03:04:05.999 XYZ", // unknown abbrev → FixedZone(0) → UTC
		"2024-02-29 00:00:00.000 UTC", // leap day
	}
	for _, ts := range cases {
		// The timezone token starts after the last space.
		tzStart := strings.LastIndexByte(ts, ' ') + 1
		want, wantOK := slowParsePG(ts)
		got, gotOK := fastParsePGTimestamp(ts, tzStart, len(ts))
		if gotOK != wantOK {
			t.Errorf("%q: ok=%v, want %v", ts, gotOK, wantOK)
			continue
		}
		if !wantOK {
			continue
		}
		if !got.Equal(want) {
			t.Errorf("%q: instant %v, want %v", ts, got, want)
		}
		if got.Format("2006-01-02 15:04:05.999 MST") != want.Format("2006-01-02 15:04:05.999 MST") {
			t.Errorf("%q: rendered %q, want %q", ts,
				got.Format("2006-01-02 15:04:05.999 MST"),
				want.Format("2006-01-02 15:04:05.999 MST"))
		}

		// Same through the []byte instantiation.
		gotB, okB := fastParsePGTimestamp([]byte(ts), tzStart, len(ts))
		if !okB || !gotB.Equal(want) {
			t.Errorf("%q ([]byte): got %v ok=%v, want %v", ts, gotB, okB, want)
		}
	}
}

// TestFastParsePGTimestamp_FallsBackOnExotic ensures the fast path
// rejects (ok=false) anything it is not strictly built for, so the
// caller's slow path keeps handling those — numeric offsets, malformed
// digits, missing fraction digits, misplaced timezone token.
func TestFastParsePGTimestamp_FallsBackOnExotic(t *testing.T) {
	cases := []string{
		"2026-02-13 12:11:59 +02",     // numeric offset
		"2026-02-13 12:11:59 +02:00",  // numeric offset, colon form
		"2026-02-13 12:11:5X UTC",     // bad digit
		"2026-02-13 12:11:59. UTC",    // bare dot, no fraction digits
		"2026-13-13 12:11:59 UTC",     // month out of range
		"2026-02-13 25:11:59 UTC",     // hour out of range
		"2026-02-13 12:11:59.12X UTC", // non-digit in fraction
	}
	for _, ts := range cases {
		tzStart := strings.LastIndexByte(ts, ' ') + 1
		if _, ok := fastParsePGTimestamp(ts, tzStart, len(ts)); ok {
			t.Errorf("%q: fast path accepted, want fallback", ts)
		}
	}
}

// TestFastParsePGTimestamp_LocalZoneDST checks that the machine's own
// zone abbreviations resolve through time.Local so DST offsets follow
// the parsed date — same as time.Parse. Skipped when the local zone is
// UTC (no abbreviation distinct from the fast-path UTC special case).
func TestFastParsePGTimestamp_LocalZoneDST(t *testing.T) {
	winterName, _ := time.Date(time.Now().Year(), 1, 15, 12, 0, 0, 0, time.Local).Zone()
	if winterName == "UTC" {
		t.Skip("local zone is UTC; nothing to assert beyond the UTC case")
	}
	ts := "2026-01-15 10:00:00.000 " + winterName
	tzStart := strings.LastIndexByte(ts, ' ') + 1
	want, wantOK := slowParsePG(ts)
	got, gotOK := fastParsePGTimestamp(ts, tzStart, len(ts))
	if gotOK != wantOK {
		t.Fatalf("ok=%v, want %v", gotOK, wantOK)
	}
	if wantOK && !got.Equal(want) {
		t.Errorf("instant %v, want %v", got, want)
	}
}

// TestZoneUnknownToTheMachine pins how a log written in another zone reads
// on a machine in UTC, the usual container: a tzdata abbreviation or a
// numeric zone keeps its offset, on the fast and the slow path; an
// ambiguous or unknown one is read as UTC.
func TestZoneUnknownToTheMachine(t *testing.T) {
	defer func(l *time.Location) { time.Local = l }(time.Local)
	time.Local = time.UTC
	zoneCache.Range(func(k, _ any) bool { zoneCache.Delete(k); return true })
	lastZone.Store(nil)

	for ts, want := range map[string]string{
		"2026-12-09 10:00:00.000 CET":   "2026-12-09T09:00:00Z",
		"2026-07-09 10:00:00.000 CEST":  "2026-07-09T08:00:00Z",
		"2026-12-09 10:00:00.000 PST":   "2026-12-09T18:00:00Z",
		"2026-12-09 10:00:00.000 NST":   "2026-12-09T13:30:00Z",
		"2026-12-09 10:00:00.000 +08":   "2026-12-09T02:00:00Z",
		"2026-12-09 10:00:00.000 -03":   "2026-12-09T13:00:00Z",
		"2026-12-09 10:00:00.000 +0545": "2026-12-09T04:15:00Z",
		"2026-12-09 10:00:00.000 -0330": "2026-12-09T13:30:00Z",
		"2026-12-09 10:00:00.000 CST":   "2026-12-09T10:00:00Z",
		"2026-12-09 10:00:00.000 XYZ":   "2026-12-09T10:00:00Z",
	} {
		slow, ok := slowParsePG(ts)
		if !ok {
			t.Fatalf("%q: not parsed", ts)
		}
		if got := slow.UTC().Format(time.RFC3339); got != want {
			t.Errorf("%q: slow path %s, want %s", ts, got, want)
		}
		tzStart := strings.LastIndexByte(ts, ' ') + 1
		if fast, ok := fastParsePGTimestamp(ts, tzStart, len(ts)); ok && !fast.Equal(slow) {
			t.Errorf("%q: fast path %s, slow path %s", ts, fast.UTC().Format(time.RFC3339), want)
		}
	}
}

// TestCSVDetectionNumericZones pins that a csvlog written in a zone tzdata
// names by its offset ("+08", "+0545") is recognized as CSV, like one in an
// abbreviation: it used to be refused as "not valid CSV".
func TestCSVDetectionNumericZones(t *testing.T) {
	const row = `,postgres,shop,55,"10.0.0.1:5432",692cb2bb.37,1,"SELECT",2026-12-09 09:00:00 UTC,3/0,0,LOG,00000,"duration: 1.000 ms  statement: select 1",,,,,,,,,"psql","client backend",,0` + "\n"
	for _, zone := range []string{"UTC", "+08", "+0545", "-0330"} {
		if sample := "2026-12-09 10:00:00.000 " + zone + row; !isCSVContent(sample + sample) {
			t.Errorf("csvlog in %s not recognized as CSV", zone)
		}
	}
}
