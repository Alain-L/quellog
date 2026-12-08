package analysis

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strings"
	"sync"
)

// builderPool reuses strings.Builder instances to reduce allocations during normalization.
var builderPool = sync.Pool{
	New: func() interface{} {
		return &strings.Builder{}
	},
}

var tempTableRegex = regexp.MustCompile(`pg_(temp|toast)(_\d+)+`)
var locationRegex = regexp.MustCompile(`(?s) at character \d+.*`)
var detailParamsRegex = regexp.MustCompile(`Key \([^)]+\)=\([^)]+\)`)

// inListRegex collapses IN-list placeholders. After the byte-pass below
// every literal becomes "?", so "IN (1, 2, 3)" and "IN ('a', 'b')" both
// reach this regex as "in (?, ?, ?)" / "in (?, ?)". They fold into the
// same canonical form so ORM-generated batches of varying sizes share a
// single signature instead of exploding into one signature per cardinality.
var inListRegex = regexp.MustCompile(`\bin \(\?(\s*,\s*\?)*\s*\)`)

// ============================================================================
// SQL Pattern Extraction (Normalization)
// ============================================================================

// normalizeQuery parameterizes an SQL query by replacing literal values with '?'.
func normalizeQuery(query string) string {
	if len(query) == 0 {
		return ""
	}

	buf := builderPool.Get().(*strings.Builder)
	buf.Reset()
	buf.Grow(len(query) / 2)
	defer builderPool.Put(buf)

	lastWasSpace := false

	for i := 0; i < len(query); i++ {
		c := query[i]

		// Handle single-quoted strings (VALUES) - replace with ?
		if c == '\'' {
			buf.WriteByte('?')
			for i+1 < len(query) {
				i++
				if query[i] == '\'' {
					if i+1 < len(query) && query[i+1] == '\'' {
						i++
					} else {
						break
					}
				}
			}
			lastWasSpace = false
			continue
		}

		// Handle double-quoted identifiers - preserve verbatim (PostgreSQL
		// is case-sensitive inside double quotes: "User" != "user").
		if c == '"' {
			buf.WriteByte('"')
			for i+1 < len(query) {
				i++
				buf.WriteByte(query[i])
				if query[i] == '"' {
					break
				}
			}
			lastWasSpace = false
			continue
		}

		// Handle whitespace
		if c == '\n' || c == '\r' || c == '\t' || c == ' ' {
			if !lastWasSpace {
				buf.WriteByte(' ')
				lastWasSpace = true
			}
			continue
		}

		// Handle PostgreSQL parameters ($1, $2)
		if c == '$' {
			buf.WriteByte('?')
			lastWasSpace = false
			for i+1 < len(query) && query[i+1] >= '0' && query[i+1] <= '9' {
				i++
			}
			continue
		}

		// Handle numbers
		if (c >= '0' && c <= '9') || (c == '-' && i+1 < len(query) && query[i+1] >= '0' && query[i+1] <= '9') {
			// Check if isolated
			isPrevIdentifier := i > 0 && isIdentifierChar(query[i-1])
			if !isPrevIdentifier {
				buf.WriteByte('?')
				lastWasSpace = false
				if c == '-' {
					i++
				}
				for i+1 < len(query) && (isDigit(query[i+1]) || query[i+1] == '.') {
					i++
				}
				continue
			}
		}

		// Default: lowercase and copy
		if c >= 'A' && c <= 'Z' {
			buf.WriteByte(c + 32)
		} else {
			buf.WriteByte(c)
		}
		lastWasSpace = false
	}

	result := buf.String()
	// Mask temporary tables (e.g. pg_temp_123 -> pg_temp_?)
	// This helps grouping queries that use different temp tables but same structure.
	// The Contains guard skips the regex engine on the overwhelmingly
	// common no-match case: a vectorized substring scan is ~30× cheaper
	// than an NFA pass over a long query, and this runs once per
	// normalized execution on the SQL hot path.
	if strings.Contains(result, "pg_t") {
		result = tempTableRegex.ReplaceAllString(result, "pg_$1_?")
	}
	// Collapse IN-list placeholders (e.g. "in (?, ?, ?)" -> "in (...)")
	// so the same query with batches of different cardinality groups under
	// a single signature. Same guard rationale: the pattern can only
	// match when the literal "in (?" is present. The collapse itself is
	// a hand-rolled byte scan: ORM batches routinely carry hundreds of
	// placeholders per list and the regex NFA was the single hottest
	// spot of the SQL goroutine on extended-protocol logs.
	if strings.Contains(result, "in (?") {
		result = collapseInLists(result)
	}
	return result
}

// collapseInLists rewrites every "in (?, ?, …, ?)" placeholder list as
// "in (...)". Byte-level equivalent of inListRegex
// (`\bin \(\?(\s*,\s*\?)*\s*\)`): the match starts at a word-bounded
// "in (", the first character inside the parens must be '?', then any
// number of ",\s*?" groups and optional trailing whitespace before the
// closing ')'. Anything else leaves the segment untouched.
func collapseInLists(s string) string {
	var b strings.Builder
	out := 0 // bytes of s already flushed to b (b empty until first match)
	i := 0
	for {
		rel := strings.Index(s[i:], "in (?")
		if rel == -1 {
			break
		}
		start := i + rel
		// Word boundary: "join (?" must not match.
		if start > 0 && isIdentifierChar(s[start-1]) {
			i = start + 2
			continue
		}
		// Scan the list body: s[start+4] == '?', then (\s*,\s*\?)*\s*')'.
		j := start + 5 // first byte after the leading '?'
		valid := false
		for j < len(s) {
			// Skip whitespace.
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
				j++
			}
			if j >= len(s) {
				break
			}
			if s[j] == ')' {
				valid = true
				j++
				break
			}
			if s[j] != ',' {
				break
			}
			j++ // consume ','
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
				j++
			}
			if j >= len(s) || s[j] != '?' {
				break
			}
			j++ // consume '?'
		}
		if !valid {
			i = start + 5
			continue
		}
		// Flush the prefix and the canonical replacement.
		b.WriteString(s[out:start])
		b.WriteString("in (...)")
		out = j
		i = j
	}
	if out == 0 {
		return s // no match — zero allocation
	}
	b.WriteString(s[out:])
	return b.String()
}

func isIdentifierChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// normalizeWhitespace collapses all whitespace into single spaces.
// Optimized to return the original string if no normalization is needed.
func normalizeWhitespace(s string) string {
	if len(s) == 0 {
		return ""
	}

	// Fast path: check if normalization is needed
	needsNormalization := false
	lastWasSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' || c == '\t' {
			needsNormalization = true
			break
		}
		if c == ' ' {
			if lastWasSpace {
				needsNormalization = true
				break
			}
			lastWasSpace = true
		} else {
			lastWasSpace = false
		}
	}
	// Also check for leading/trailing spaces
	if !needsNormalization && len(s) > 0 {
		if s[0] == ' ' || s[len(s)-1] == ' ' {
			needsNormalization = true
		}
	}

	if !needsNormalization {
		return s // No allocation!
	}

	// Slow path: build normalized string
	buf := builderPool.Get().(*strings.Builder)
	buf.Reset()
	buf.Grow(len(s))
	defer builderPool.Put(buf)

	lastWasSpace = false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' || c == '\t' || c == ' ' {
			if !lastWasSpace {
				buf.WriteByte(' ')
				lastWasSpace = true
			}
			continue
		}
		buf.WriteByte(c)
		lastWasSpace = false
	}
	return strings.TrimSpace(buf.String())
}

// ============================================================================
// Hash & ID Generation
// ============================================================================

// GenerateQueryID creates a short, human-readable identifier for an SQL query.
func GenerateQueryID(rawQuery, normalizedQuery string) (id, fullHash string) {
	prefix := detectQueryPrefix(rawQuery)
	hashBytes := md5.Sum([]byte(normalizedQuery))
	fullHash = hex.EncodeToString(hashBytes[:])
	shortHash := generateShortHash(hashBytes[:])
	id = prefix + shortHash
	return
}

func detectQueryPrefix(rawQuery string) string {
	query := skipLeadingComments(rawQuery)
	prefix := "xx-"
	for _, p := range queryPrefixes {
		if matchesKeyword(query, p.keyword) {
			prefix = p.prefix
			break
		}
	}
	return prefix
}

func skipLeadingComments(query string) string {
	i := 0
	n := len(query)
	for i < n {
		if query[i] == ' ' || query[i] == '\t' || query[i] == '\n' || query[i] == '\r' {
			i++
			continue
		}
		if i+1 < n && query[i] == '/' && query[i+1] == '*' {
			i += 2
			depth := 1
			for i+1 < n && depth > 0 {
				if query[i] == '/' && query[i+1] == '*' {
					depth++
					i += 2
				} else if query[i] == '*' && query[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		if i+1 < n && query[i] == '-' && query[i+1] == '-' {
			i += 2
			for i < n && query[i] != '\n' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		break
	}
	if i >= n {
		return ""
	}
	return query[i:]
}

func matchesKeyword(query, keyword string) bool {
	if len(query) < len(keyword) {
		return false
	}
	for i := 0; i < len(keyword); i++ {
		c := query[i]
		if c >= 'a' && c <= 'z' {
			c -= 32
		}
		if c != keyword[i] {
			return false
		}
	}
	return true
}

func generateShortHash(hashBytes []byte) string {
	return generateShortHashN(hashBytes, 6)
}

// generateShortHashN returns the first n base64 alphanumeric characters
// from the hash, skipping +/= padding chars. Used at length 6 for SQL
// query IDs (cardinality up to 100k+) and length 4 for event pattern
// IDs (capped at 1000 patterns by EventAnalyzer, much smaller hash
// space sufficient — see GenerateEventID).
func generateShortHashN(hashBytes []byte, n int) string {
	b64 := base64.StdEncoding.EncodeToString(hashBytes)
	out := make([]byte, n)
	j := 0
	for i := 0; i < len(b64) && j < n; i++ {
		c := b64[i]
		if c != '+' && c != '/' && c != '=' {
			out[j] = c
			j++
		}
	}
	return string(out)
}

// GenerateEventID builds a stable, short, human-typeable identifier for
// an event pattern: <severity-prefix>-<4-char-hash>. The 4-char base64
// suffix gives a 14.7 M space; with EventAnalyzer's hard 1000-pattern
// cap (and ≤ 250 patterns expected per severity in the worst case),
// the per-severity collision risk stays around 0.2 % — acceptable for a
// CLI handle the user types into --event-detail. Severity prefixes:
//
//	pa- PANIC, fa- FATAL, er- ERROR, wa- WARNING.
//
// Returns "" for severities we don't track patterns for (LOG, INFO,
// DEBUG, NOTICE).
func GenerateEventID(severity, normalized string) string {
	prefix := eventSeverityPrefix(severity)
	if prefix == "" {
		return ""
	}
	hashBytes := md5.Sum([]byte(normalized))
	return prefix + "-" + generateShortHashN(hashBytes[:], 4)
}

// eventSeverityPrefix maps a PostgreSQL severity to its 2-char ID
// prefix, or "" if the severity is informational and not tracked as a
// distinct pattern by EventAnalyzer.
func eventSeverityPrefix(severity string) string {
	switch severity {
	case "PANIC":
		return "pa"
	case "FATAL":
		return "fa"
	case "ERROR":
		return "er"
	case "WARNING":
		return "wa"
	default:
		return ""
	}
}

// ============================================================================

// Event Pattern Extraction (Normalization)

// ============================================================================

// NormalizeEvent transforms a raw log message into a generic fingerprint.

// It removes severity prefixes, masks quoted identifiers/values, and numbers.

//

// Example:

//   Input:  "ERROR: relation \"users\" does not exist at character 15"

//   Output: "relation ? does not exist at character ?"

func NormalizeEvent(msg string) string {

	if len(msg) == 0 {

		return ""

	}

	// 1. Strip everything before known severity markers to focus on the core message.

	// PostgreSQL stderr/syslog messages often include "[pid] sqlstate: db=... user=... "

	// before the severity level.

	severities := []string{"PANIC:", "FATAL:", "ERROR:", "WARNING:", "NOTICE:", "LOG:", "INFO:", "DEBUG:", "DETAIL:", "HINT:", "CONTEXT:", "STATEMENT:"}

	start := 0

	for _, sev := range severities {

		if idx := strings.Index(msg, sev); idx != -1 {

			start = idx + len(sev)

			break

		}

	}

	// If no severity marker found, check for a simple colon at the beginning (legacy/simple formats)

	if start == 0 {

		if idx := strings.IndexByte(msg, ':'); idx != -1 && idx < 15 {

			start = idx + 1

		}

	}

	msg = msg[start:]

	// Skip extra spaces after the marker

	for len(msg) > 0 && (msg[0] == ' ' || msg[0] == '\t') {

		msg = msg[1:]

	}

	// log_error_verbosity = verbose puts the SQLSTATE right after the marker

	// ("ERROR:  42P01: relation ..."): drop it so the pattern matches the default mode.

	if len(msg) >= 7 && msg[5] == ':' && msg[6] == ' ' && isValidSQLSTATEClass(msg[0]) &&

		isSQLSTATEChar(msg[1]) && isSQLSTATEChar(msg[2]) && isSQLSTATEChar(msg[3]) && isSQLSTATEChar(msg[4]) {

		msg = msg[7:]

	}

	if len(msg) == 0 {

		return ""

	}

	// 2. Strip technical suffixes often appended by CSV/JSON parsers.

	// We want the clean message signature, not the variable context.

	// Look for standard PostgreSQL metadata keywords that might appear after the main message.

	suffixes := []string{

		" DETAIL:",

		" HINT:",

		" QUERY:",

		" STATEMENT:",

		" CONTEXT:",

		" SQLSTATE =",

		" LOCATION:",
	}

	shortestIdx := -1

	for _, suffix := range suffixes {

		if idx := strings.Index(msg, suffix); idx != -1 {

			if shortestIdx == -1 || idx < shortestIdx {

				shortestIdx = idx

			}

		}

	}

	if shortestIdx != -1 {

		msg = msg[:shortestIdx]

	}

	// 3. Strip location info which prevents grouping

	// e.g. "syntax error at character 14" vs "syntax error at character 25"

	msg = locationRegex.ReplaceAllString(msg, "")

	// Mask variable details in unique constraint violations

	// e.g. "Key (email)=(foo@bar.com) already exists." -> "Key (?)=(?) already exists."

	msg = detailParamsRegex.ReplaceAllString(msg, "Key (?)=(?)")

	buf := builderPool.Get().(*strings.Builder)

	buf.Reset()

	buf.Grow(len(msg))

	defer builderPool.Put(buf)

	lastWasSpace := false

	for i := 0; i < len(msg); i++ {

		c := msg[i]

		// Handle double-quoted identifiers ("users")

		if c == '"' {

			buf.WriteByte('?')

			for i+1 < len(msg) {

				i++

				if msg[i] == '"' {

					break

				}

			}

			lastWasSpace = false

			continue

		}

		// Handle single-quoted values ('2025-01-01')
		if c == '\'' {
			// Heuristic: letter'letter = linguistic apostrophe (French/English),
			// not a SQL string delimiter. E.g. "d'exécution", "n'existe", "don't"
			prevIsLetter := i > 0 && isLetter(msg[i-1])
			nextIsLetter := i+1 < len(msg) && isLetter(msg[i+1])
			if prevIsLetter && nextIsLetter {
				buf.WriteByte(c)
				lastWasSpace = false
				continue
			}

			// SQL string literal: consume until closing quote
			buf.WriteByte('?')
			for i+1 < len(msg) {
				i++
				if msg[i] == '\'' {
					if i+1 < len(msg) && msg[i+1] == '\'' {
						i++
					} else {
						break
					}
				}
			}
			lastWasSpace = false
			continue
		}

		// Handle numbers (isolated integers)

		if c >= '0' && c <= '9' {

			isPrevIdentifier := i > 0 && isIdentifierChar(msg[i-1])

			if !isPrevIdentifier {

				buf.WriteByte('?')

				for i+1 < len(msg) && isDigit(msg[i+1]) {

					i++

				}

				lastWasSpace = false

				continue

			}

		}

		// Handle whitespace

		if c == '\n' || c == '\r' || c == '\t' || c == ' ' {

			if !lastWasSpace {

				buf.WriteByte(' ')

				lastWasSpace = true

			}

			continue

		}

		buf.WriteByte(c)

		lastWasSpace = false

	}

	return strings.TrimSpace(buf.String())

}
