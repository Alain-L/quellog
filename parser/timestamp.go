package parser

import (
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// normalizeZone ensures UTC-offset timestamps carry time.UTC as their
// Location rather than a FixedZone("", 0). Go's time.Parse maps the
// zero offset to one or the other depending on the input format and
// platform (e.g. "+00:00" on macOS yields FixedZone; on Linux it can
// yield time.UTC). Downstream formatters that use the "MST" directive
// then render "+0000" vs "UTC" inconsistently. Calling this helper
// right after time.Parse keeps all zero-offset timestamps as time.UTC
// so output is deterministic.
func normalizeZone(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	if _, offset := t.Zone(); offset == 0 {
		return t.UTC()
	}
	return t
}

// noZone is the location of a timestamp written without a zone (BSD
// syslog's "Dec 19 20:45:14"). It reads and prints as UTC, the instant the
// reports have always given such a line, but the true instant is unknown:
// the fields are those of the clock of the machine that wrote the log.
// PassesFilters compares such an entry to --last on the wall clock.
var noZone = time.FixedZone("UTC", 0)

// WallClock projects a timestamp onto its own wall clock, expressed as the
// equivalent civil instant in UTC: a value whose UTC fields read exactly what
// the original displayed in its zone (e.g. 09:00 CET -> 09:00 UTC). This lets
// time-range filters compare a naive --begin/--end (which carries no zone) to
// log entries regardless of the log's or the machine's timezone — the same
// civil-time alignment the --split bucketing uses. Zero times pass through.
func WallClock(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	_, off := t.Zone()
	return t.Add(time.Duration(off) * time.Second)
}

// parseTime wraps time.Parse and normalizes zero-offset zones to UTC.
// All parsers should use this helper instead of time.Parse directly.
func parseTime(layout, value string) (time.Time, error) {
	t, err := time.Parse(layout, value)
	if err != nil && strings.HasSuffix(layout, "MST") {
		// "MST" reads tzdata's whole-hour numeric zones ("+08") but not
		// the half-hour ones ("+0545", "-0330"), which "-0700" does.
		if t2, err2 := time.Parse(strings.TrimSuffix(layout, "MST")+"-0700", value); err2 == nil {
			t, err = t2, nil
		}
	}
	if err != nil {
		return t, err
	}
	// time.Parse reads an abbreviation the machine does not know with a
	// zero offset: give it its own.
	if name, off := t.Zone(); off == 0 && name != "" && name != "UTC" && name != "GMT" {
		if o, ok := zoneOffset(name); ok && o != 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.FixedZone(name, o))
		}
	}
	return normalizeZone(t), nil
}

// zoneOffsets holds the abbreviations tzdata writes in a log, each with the
// UTC offset it stands for (the daylight name carries its own), so a log
// keeps its offset on a machine whose zone does not know them. PST is the
// Pacific's, though the Philippines write it too.
var zoneOffsets = map[string]int{
	"WET": 0, "WEST": 1, "CET": 1, "CEST": 2, "EET": 2, "EEST": 3, "MSK": 3,
	"EST": -5, "EDT": -4, "MST": -7, "MDT": -6, "PST": -8, "PDT": -7,
	"AKST": -9, "AKDT": -8, "HST": -10, "AST": -4, "ADT": -3,
	"BST": 1, "IDT": 3, "WAT": 1, "CAT": 2, "EAT": 3, "SAST": 2,
	"PKT": 5, "WIB": 7, "WITA": 8, "WIT": 9, "HKT": 8, "JST": 9, "KST": 9,
	"AWST": 8, "AEST": 10, "AEDT": 11, "NZST": 12, "NZDT": 13,
}

// halfHourZones are the abbreviations whose offset is not a whole hour,
// in minutes.
var halfHourZones = map[string]int{"NST": -210, "NDT": -150, "ACST": 570, "ACDT": 630}

// ambiguousZones are abbreviations tzdata gives to more than one offset
// (CST: Chicago, Shanghai, Havana; IST: India, Ireland, Israel): they stay
// at a zero offset, with a warning.
var ambiguousZones = map[string]bool{"CST": true, "CDT": true, "IST": true}

var warnedZones sync.Map

// zoneOffset returns the UTC offset, in seconds, of a zone abbreviation the
// machine does not know: a name of zoneOffsets or a whole-hour numeric one
// tzdata writes for many zones ("+08", "-03"). ok is false otherwise,
// after a warning (once per name) that the times are read as UTC.
func zoneOffset(name string) (int, bool) {
	if h, ok := zoneOffsets[name]; ok {
		return h * 3600, true
	}
	if m, ok := halfHourZones[name]; ok {
		return m * 60, true
	}
	if len(name) == 3 && (name[0] == '+' || name[0] == '-') && isDigitByte(name[1]) && isDigitByte(name[2]) {
		off := (int(name[1]-'0')*10 + int(name[2]-'0')) * 3600
		if name[0] == '-' {
			off = -off
		}
		return off, true
	}
	if _, warned := warnedZones.LoadOrStore(name, true); !warned {
		why := "unknown"
		if ambiguousZones[name] {
			why = "ambiguous"
		}
		slog.Warn("time zone "+why+" to this machine; its times are read as UTC (set log_timezone to UTC or to this machine's zone)", "zone", name)
	}
	return 0, false
}

// zoneCache memoizes timezone-name → *time.Location resolutions for
// the fast path. A log file carries one or two distinct zone names
// (standard + DST variants), so the map stays tiny and lock-free
// reads dominate.
var zoneCache sync.Map // string → *time.Location

// zoneEntry is the single-slot hot cache for the most recent zone
// name seen by fastParsePGTimestamp.
type zoneEntry struct {
	name string
	loc  *time.Location
}

var lastZone atomic.Pointer[zoneEntry]

// resolveZoneName maps a zone abbreviation from a PG log prefix to a
// Location, reproducing exactly what time.Parse("… MST") + the
// normalizeZone helper would produce:
//   - "UTC"/"GMT" → time.UTC
//   - the machine's local zone names (standard AND daylight) →
//     time.Local, so time.Date resolves the per-date DST offset just
//     like time.Parse does
//   - an abbreviation of zoneOffsets (or numeric) → its own offset
//   - any other abbreviation → FixedZone(name, 0), which
//     normalizeZone then folds to UTC — same as the slow path
func resolveZoneName(name string) *time.Location {
	if v, ok := zoneCache.Load(name); ok {
		return v.(*time.Location)
	}
	var loc *time.Location
	if name == "UTC" || name == "GMT" {
		loc = time.UTC
	} else {
		winter, _ := time.Date(time.Now().Year(), 1, 15, 12, 0, 0, 0, time.Local).Zone()
		summer, _ := time.Date(time.Now().Year(), 7, 15, 12, 0, 0, 0, time.Local).Zone()
		if name == winter || name == summer {
			loc = time.Local
		} else {
			off, _ := zoneOffset(name)
			loc = time.FixedZone(name, off)
		}
	}
	zoneCache.Store(name, loc)
	return loc
}

// fastParsePGTimestamp decodes the canonical PostgreSQL log_line_prefix
// timestamp "YYYY-MM-DD HH:MM:SS[.fff] TZ" directly from the input —
// no time.Parse, no intermediate string allocation. Generic over
// string and []byte so both the bytes hot path and the string-based
// syslog/normalized-entry path share one implementation. The caller
// has already validated the separator positions ('-', '-', ' ', ':',
// ':'); this function validates the digits, the optional fractional
// part, and resolves the zone via resolveZoneName. ok=false on any
// deviation so callers fall back to the slow parseTime path, keeping
// behavior strictly identical on exotic formats (numeric offsets,
// localized names, …).
func fastParsePGTimestamp[T string | []byte](b T, tzStart, tzEnd int) (time.Time, bool) {
	// Digits of the fixed date/time part.
	year, ok := atoi4(b, 0)
	if !ok {
		return time.Time{}, false
	}
	month, ok := atoi2(b, 5)
	if !ok || month < 1 || month > 12 {
		return time.Time{}, false
	}
	day, ok := atoi2(b, 8)
	if !ok || day < 1 || day > 31 {
		return time.Time{}, false
	}
	hour, ok := atoi2(b, 11)
	if !ok || hour > 23 {
		return time.Time{}, false
	}
	minute, ok := atoi2(b, 14)
	if !ok || minute > 59 {
		return time.Time{}, false
	}
	sec, ok := atoi2(b, 17)
	if !ok || sec > 59 { // time.Parse rejects :60 (no leap-second leniency); stay in parity
		return time.Time{}, false
	}

	// Optional fractional seconds: ".” followed by 1-9 digits, ending
	// right where the timezone token starts (minus its leading space).
	nanos := 0
	fracEnd := 19
	if 19 < len(b) && b[19] == '.' {
		i := 20
		mult := 100_000_000
		for i < tzStart-1 && i < len(b) {
			c := b[i]
			if c < '0' || c > '9' {
				return time.Time{}, false
			}
			if mult > 0 {
				nanos += int(c-'0') * mult
				mult /= 10
			}
			i++
		}
		if i == 20 { // bare "." with no digits
			return time.Time{}, false
		}
		fracEnd = i
	}
	// The byte right before tzStart must be the separating space and
	// the fraction (or seconds) must end exactly there.
	if fracEnd != tzStart-1 || b[fracEnd] != ' ' {
		return time.Time{}, false
	}

	// Timezone token: alphabetic abbreviations only — anything else
	// (numeric offsets like "+02:00") falls back to the slow path.
	for i := tzStart; i < tzEnd; i++ {
		c := b[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return time.Time{}, false
		}
	}
	// Single-entry hot cache in front of zoneCache: a log file almost
	// always carries one zone name, and the string(bytes) == string
	// comparison below is allocation-free (compiler-optimized), so the
	// per-line string conversion only happens on a zone change.
	var loc *time.Location
	if e := lastZone.Load(); e != nil && string(b[tzStart:tzEnd]) == e.name {
		loc = e.loc
	} else {
		name := string(b[tzStart:tzEnd])
		loc = resolveZoneName(name)
		lastZone.Store(&zoneEntry{name: name, loc: loc})
	}

	t := time.Date(year, time.Month(month), day, hour, minute, sec, nanos, loc)
	return normalizeZone(t), true
}

// atoi2 converts two ASCII digits at b[i], b[i+1]. ok=false on any
// non-digit.
func atoi2[T string | []byte](b T, i int) (int, bool) {
	if b[i] < '0' || b[i] > '9' || b[i+1] < '0' || b[i+1] > '9' {
		return 0, false
	}
	return int(b[i]-'0')*10 + int(b[i+1]-'0'), true
}

// atoi4 converts four ASCII digits at b[i..i+3]. ok=false on any
// non-digit.
func atoi4[T string | []byte](b T, i int) (int, bool) {
	hi, ok := atoi2(b, i)
	if !ok {
		return 0, false
	}
	lo, ok := atoi2(b, i+2)
	if !ok {
		return 0, false
	}
	return hi*100 + lo, true
}
