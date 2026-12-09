// Package parser provides log file parsing and format detection for PostgreSQL logs.
// It supports multiple formats: stderr/syslog, CSV, and JSON.
package parser

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// utf8BOM is the UTF-8 byte-order mark some editors/Windows tooling prepend.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// skipBOM returns a reader positioned just past a leading UTF-8 BOM, if one is
// present. PostgreSQL never emits a BOM, but logs round-tripped through Windows
// or PowerShell redirection often carry one; left in place it pushes the first
// record off every parser's entry/timestamp heuristics (silently dropping it
// for stderr, failing detection for CSV/JSON). All three parseReader paths wrap
// their input with this, so the fix covers plain, compressed and tar inputs.
func skipBOM(r io.Reader) io.Reader {
	var head [3]byte
	n, _ := io.ReadFull(r, head[:])
	if n == 3 && bytes.Equal(head[:], utf8BOM) {
		return r // BOM consumed; stream now starts at the first real byte
	}
	// Not a (complete) BOM — replay whatever we read ahead of the rest.
	return io.MultiReader(bytes.NewReader(head[:n]), r)
}

// Detection errors - used to distinguish between different failure causes
var (
	ErrFileEmpty     = errors.New("file is empty")
	ErrBinaryFile    = errors.New("file appears to be binary")
	ErrInvalidFormat = errors.New("file content doesn't match expected format for extension")
	ErrUnknownFormat = errors.New("unable to detect log format")
)

// Constants for format detection
const (
	// sampleBufferSize is the initial buffer size for reading file samples
	sampleBufferSize = 32 * 1024 // 32 KB

	// extendedSampleLines is the number of lines to read when initial sample has no newlines
	extendedSampleLines = 5

	// minCSVFields is the minimum number of fields expected in a PostgreSQL CSV log
	minCSVFields = 12

	// minCSVCommas is the minimum number of commas expected in a CSV log line
	minCSVCommas = 12

	// binaryThreshold is the maximum ratio of non-printable characters before considering a file binary
	binaryThreshold = 0.3
)

// Regex patterns for format detection (compiled once at init time)
var (
	// csvTimestampRegex matches PostgreSQL CSV log timestamp format
	// (zone abbreviation or tzdata's numeric zone: "+08", "+0545").
	csvTimestampRegex = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)?(?: (?:[A-Z]{2,5}|[+-]\d{2}(?:\d{2})?))?$`)

	// logPatterns define various PostgreSQL log format patterns
	logPatterns = []*regexp.Regexp{
		// Pattern 1: ISO-style timestamp (2025-01-01 12:00:00 or 2025-01-01T12:00:00)
		// with optional fractional seconds, timezone, and log level
		regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?: [A-Z]{2,5})?.*?\b(?:LOG|WARNING|ERROR|FATAL|PANIC|DETAIL|STATEMENT|HINT|CONTEXT):\s+`),

		// Pattern 2: Syslog BSD format (Mon  3 12:34:56)
		// with host, process info, and log level
		regexp.MustCompile(`^[A-Z][a-z]{2}\s+\d+\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:\s+[A-Z]{2,5})?\s+\S+\s+\S+\[\d+\]:(?:\s+\[[^\]]+\])?\s+\[\d+(?:-\d+)?\].*?\b(?:LOG|WARNING|ERROR|FATAL|PANIC|DETAIL|STATEMENT|HINT|CONTEXT):\s+`),

		// Pattern 3: Epoch timestamp or simple date-time
		regexp.MustCompile(`^(?:\d{10}\.\d{3}|\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}).*?\b(?:LOG|WARNING|ERROR|FATAL|PANIC|DETAIL|STATEMENT|HINT|CONTEXT):\s+`),

		// Pattern 4: Minimal ISO format with basic log levels
		regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}.*?\b(?:LOG|ERROR|WARNING|FATAL|PANIC):\s+`),

		// Pattern 5: Syslog RFC5424 format (<priority>version timestamp)
		// Example: <134>1 2025-11-30T21:10:20+00:00 host postgres ...LOG:
		regexp.MustCompile(`^<\d+>\d+\s+\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}.*?\b(?:LOG|WARNING|ERROR|FATAL|PANIC|DETAIL|STATEMENT|HINT|CONTEXT):\s+`),

		// Pattern 6: Syslog ISO format (timestamp with timezone offset followed by host)
		// Example: 2025-11-30T21:10:20+00:00 172.20.0.2 postgres[55]: ...LOG:
		regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}[+-]\d{2}:\d{2}\s+\S+\s+\S+\[\d+\]:.*?\b(?:LOG|WARNING|ERROR|FATAL|PANIC|DETAIL|STATEMENT|HINT|CONTEXT):\s+`),
	}

	// anyTimestampRegex matches a PostgreSQL date-time anywhere in a line (not
	// anchored). Used by detectLeadingPrefix to locate a timestamp that a
	// custom log_line_prefix pushed off column 0 with a literal prefix.
	anyTimestampRegex = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}`)
)

// ParseFile detects the log format and parses the file in streaming mode.
// It automatically detects whether the file is in stderr/syslog, CSV, or JSON format.
// Returns an error if the format is unknown or parsing fails.
func ParseFile(filename string, out chan<- []LogEntry) error {
	return ParseFileTrack(filename, out, AllMembers)
}

// ParseFileTrack is ParseFile for one track of a run: an archive reads
// only the members of that track (see ArchiveTrack); any other input is
// read whole.
func ParseFileTrack(filename string, out chan<- []LogEntry, track ArchiveTrack) error {
	parser, err := detectParser(filename)
	if err != nil {
		return fmt.Errorf("%s: %w", filename, err)
	}
	// A detector returning (nil, nil) would segfault on the call below. No
	// path does today — the compression router reports an error instead of
	// handing back a nil parser — but the contract is one new format away
	// from being broken again, so report the file rather than crash the run.
	if parser == nil {
		return fmt.Errorf("%s: %w", filename, ErrUnknownFormat)
	}
	setArchiveTrack(parser, track)
	return parser.Parse(filename, out)
}

// ArchiveTrack selects the members an archive parse reads. A single run
// may analyze PostgreSQL and pgBouncer logs on two tracks; an archive
// holding both is then read once per track (ParseFileTrack), each keeping
// its own members. The zero value reads every member.
type ArchiveTrack int

const (
	AllMembers ArchiveTrack = iota
	PostgresMembers
	PoolerMembers
)

// formatWrapper is implemented by the parsers that stand in front of a
// payload whose real format only becomes visible once the wrapper is
// opened: the compression wrapper and the archive parsers. Detection
// resolves the wrapper, so DetectFileFormat asks it what it holds instead
// of reporting every compressed or archived input as "stderr" — which sent
// a pgBouncer log in a .gz or a .tgz straight to the PostgreSQL analyzer.
type formatWrapper interface {
	// innerFormats returns the formats ("csv", "json", "pgbouncer" or
	// "stderr") the wrapped payload holds, each once, in the order met,
	// or nothing when they cannot be determined. An archive may hold
	// several. filename is the wrapper's own path, for the
	// implementations that must reopen it.
	innerFormats(filename string) []string
}

// DetectFileFormat detects the log format of a file without parsing it.
// Returns "csv", "json", "pgbouncer", or "stderr" (for stderr/syslog
// formats); for an archive, the format of its first log. Returns empty
// string if the format cannot be detected.
func DetectFileFormat(filename string) string {
	if formats := InputFormats(filename); len(formats) > 0 {
		return formats[0]
	}
	return ""
}

// InputFormats is DetectFileFormat for an input that may hold several
// logs: every format an archive's members carry, each once.
func InputFormats(filename string) []string {
	parser, err := detectParser(filename)
	if err != nil {
		return nil
	}
	switch p := parser.(type) {
	case *CsvParser:
		return []string{"csv"}
	case *JsonParser:
		return []string{"json"}
	case *PgBouncerParser:
		return []string{"pgbouncer"}
	case formatWrapper:
		if formats := p.innerFormats(filename); len(formats) > 0 {
			return formats
		}
	}
	return []string{"stderr"}
}

// detectParser reads a sample from the file to identify its format.
// It tries to detect the format based on file extension first, then falls back
// to content-based detection.
//
// Detection order:
//  1. Check file existence and size
//  2. Read a sample (32KB or until 5 newlines)
//  3. Check for binary content
//  4. Try extension-based detection (.log, .csv, .json)
//  5. Fall back to content-based detection
//
// Returns a LogParser and nil error on success, or nil parser and a typed error on failure.
func detectParser(filename string) (LogParser, error) {
	// Check for compressed files and tar archives (handled by compression.go or stub)
	if parser, err, handled := detectCompressedFile(filename); handled {
		return parser, err
	}

	// Step 1: Validate file exists and is not empty
	fi, err := os.Stat(filename)
	if err != nil {
		slog.Error("cannot stat file", "file", filename, "err", err)
		return nil, fmt.Errorf("%w: %v", ErrUnknownFormat, err)
	}
	if fi.Size() == 0 {
		slog.Warn("file is empty", "file", filename)
		return nil, ErrFileEmpty
	}

	// Step 2: Open file and read sample
	f, err := os.Open(filename)
	if err != nil {
		slog.Error("cannot open file", "file", filename, "err", err)
		return nil, fmt.Errorf("%w: %v", ErrUnknownFormat, err)
	}
	defer f.Close()

	sample, err := readFileSample(f)
	if err != nil {
		slog.Error("failed to read sample", "file", filename, "err", err)
		return nil, fmt.Errorf("%w: %v", ErrUnknownFormat, err)
	}
	// A leading UTF-8 BOM (common on Windows/PowerShell-redirected logs) must
	// not leak into format detection — it would push the first line off the
	// timestamp/CSV/JSON heuristics. The parsers strip it too (see skipBOM).
	sample = strings.TrimPrefix(sample, "\ufeff")

	// Step 3: Check for binary content
	if isBinaryContent(sample) {
		slog.Error("file appears to be binary, binary formats not supported", "file", filename)
		return nil, ErrBinaryFile
	}

	// Step 4: Try extension-based detection
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	parser := detectByExtension(filename, ext, sample)
	if parser != nil {
		return parser, nil
	}

	// Step 5: Fall back to content-based detection
	// Only try content detection if extension was unknown (not csv/json/log)
	// If extension was known but content didn't match, we already logged a specific error
	if ext == "csv" || ext == "json" || ext == "log" {
		// Extension was known but content validation failed - error already logged
		return nil, ErrInvalidFormat
	}

	parser = detectByContent(filename, sample)
	if parser != nil {
		return parser, nil
	}

	return nil, ErrUnknownFormat
}

// readFileSample reads a representative sample from the file.
// It reads up to sampleBufferSize bytes, ensuring we don't cut a line in the middle.
// If no newlines are found in the initial buffer, it extends the read.
func readFileSample(f *os.File) (string, error) {
	buf := make([]byte, sampleBufferSize)
	// io.ReadFull, not a bare Read: only a genuine end of file may shorten
	// the read, which is what the whole-file shortcut below relies on.
	n, err := io.ReadFull(f, buf)
	atEOF := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if err != nil && !atEOF {
		return "", err
	}
	if n == 0 {
		return "", io.EOF
	}

	rawSample := string(buf[:n])

	// The file ended inside the buffer, so whatever follows the last newline
	// is a complete final line, not a truncated one — keep it. Trimming it
	// unconditionally threw away the last line of every file written without
	// a trailing newline, which on a two-line log is half the content and
	// enough to fail detection.
	if atEOF {
		return rawSample, nil
	}

	lastNewline := strings.LastIndex(rawSample, "\n")

	// If no newlines found, try to read more lines
	if lastNewline == -1 {
		extendedSample, err := readUntilNLines(f, extendedSampleLines)
		if err != nil {
			return "", fmt.Errorf("extending read: %w", err)
		}
		if extendedSample == "" {
			return "", fmt.Errorf("no newlines found in file")
		}
		return extendedSample, nil
	}

	// Return sample without the last incomplete line
	return rawSample[:lastNewline], nil
}

// readUntilNLines reads from the file until n complete lines are found.
// Returns the accumulated text or an error.
func readUntilNLines(f *os.File, n int) (string, error) {
	var sample strings.Builder
	var lineCount int

	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 4*1024*1024)
	for scanner.Scan() {
		sample.WriteString(scanner.Text())
		sample.WriteString("\n")
		lineCount++
		if lineCount >= n {
			break
		}
	}

	if err := scanner.Err(); err != nil {
		return "", err
	}

	return sample.String(), nil
}

// detectByExtension attempts to detect the parser based on file extension.
// Returns nil if the extension doesn't match or content validation fails.
func detectByExtension(filename, ext, sample string) LogParser {
	if looksLikePatroni(sample) {
		return &PatroniParser{}
	}
	switch ext {
	case "json", "jsonl":
		if isJSONContent(sample) {
			return &JsonParser{}
		}
		slog.Error("file has .json/.jsonl extension but content is not valid JSON", "file", filename)
		return nil

	case "csv":
		if isCSVContent(sample) {
			return &CsvParser{}
		}
		slog.Error("file has .csv extension but content is not valid CSV", "file", filename)
		return nil

	case "log":
		if looksLikePgBouncer(sample) {
			slog.Info("detected pgBouncer format", "file", filename)
			return &PgBouncerParser{}
		}
		if isLogContent(sample) {
			return &StderrParser{}
		}
		// Prefix before pgBackRest: a prefixed PostgreSQL log holding a
		// pgBackRest banner must keep its prefix.
		if n := detectLeadingPrefix(sample); n > 0 {
			slog.Warn("literal prefix before timestamp detected and stripped", "file", filename, "prefix_len", n)
			return &StderrParser{prefixLen: n}
		}
		if looksLikePgBackRest(sample) {
			return &StderrParser{}
		}
		slog.Error("file has .log extension but content is not valid log format", "file", filename)
		return nil

	default:
		return nil
	}
}

// detectByContent attempts to detect the parser based on file content.
// This is used when the file extension doesn't provide enough information.
func detectByContent(filename, sample string) LogParser {
	switch sampleFormat(sample) {
	case "pgbouncer":
		slog.Info("detected pgBouncer format (unknown extension)", "file", filename)
		return &PgBouncerParser{}
	case "json":
		slog.Info("detected JSON format (unknown extension)", "file", filename)
		return &JsonParser{}
	case "csv":
		slog.Info("detected CSV format (unknown extension)", "file", filename)
		return &CsvParser{}
	case "stderr":
		slog.Info("detected stderr/syslog format (unknown extension)", "file", filename)
		return &StderrParser{}
	}
	if n := detectLeadingPrefix(sample); n > 0 {
		slog.Info("detected stderr format with a literal prefix (unknown extension)", "file", filename, "prefix_len", n)
		return &StderrParser{prefixLen: n}
	}
	if looksLikePgBackRest(sample) {
		slog.Info("detected pgBackRest format (unknown extension)", "file", filename)
		return &StderrParser{}
	}
	slog.Error("unknown log format", "file", filename)
	return nil
}

// sampleFormat names the format of a content sample: the one order of
// discriminators both detectByContent and the archive-member probe use.
// It builds no parser and logs nothing. Returns "" when nothing matches.
func sampleFormat(sample string) string {
	switch {
	case looksLikePgBouncer(sample):
		return "pgbouncer"
	case isJSONContent(sample):
		return "json"
	case isCSVContent(sample):
		return "csv"
	case isLogContent(sample):
		return "stderr"
	default:
		return ""
	}
}

// ============================================================================
// Format validation functions
// ============================================================================

// isJSONContent checks if the sample appears to be valid JSON log content.
// It verifies:
//  1. Sample is not empty
//  2. Starts with '{' or '['
//  3. Can be unmarshaled as JSON (either single object/array or JSONL)
//  4. Contains timestamp-related fields
func isJSONContent(sample string) bool {
	trimmed := strings.TrimSpace(sample)

	if trimmed == "" {
		return false
	}

	// Must start with '{' or '['
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return false
	}

	// Try to unmarshal as a single JSON object/array first
	// If the sample is truncated (common with large JSON arrays), validation may fail
	// but we can still detect it as JSON by checking the structure
	var js interface{}
	err := json.Unmarshal([]byte(trimmed), &js)

	// If unmarshaling the full sample fails, try JSONL format (newline-delimited JSON)
	// or check if it's a truncated JSON array with valid structure
	if err != nil {
		// For JSON arrays, the sample might be truncated mid-entry
		// Check if it starts like a JSON array with objects
		if strings.HasPrefix(trimmed, "[") {
			// Look for opening of first object
			firstObjStart := strings.Index(trimmed, "{")
			if firstObjStart == -1 {
				return false
			}
			// Try to extract and validate the first complete object
			objDepth := 0
			inString := false
			escape := false
			for i := firstObjStart; i < len(trimmed); i++ {
				c := trimmed[i]

				if escape {
					escape = false
					continue
				}

				if c == '\\' {
					escape = true
					continue
				}

				if c == '"' && !escape {
					inString = !inString
					continue
				}

				if inString {
					continue
				}

				if c == '{' {
					objDepth++
				} else if c == '}' {
					objDepth--
					if objDepth == 0 {
						// Found a complete object
						firstObj := trimmed[firstObjStart : i+1]
						if err := json.Unmarshal([]byte(firstObj), &js); err == nil {
							// Valid JSON object in array
							goto checkFields
						}
						return false
					}
				}
			}
			// Couldn't find a complete object, but structure looks like JSON array
			goto checkFields
		}

		// Try JSONL format (newline-delimited JSON)
		lines := strings.Split(trimmed, "\n")
		if len(lines) == 0 {
			return false
		}

		firstLine := strings.TrimSpace(lines[0])
		if firstLine == "" {
			return false
		}

		if err := json.Unmarshal([]byte(firstLine), &js); err != nil {
			return false
		}
	}

checkFields:
	// Check for timestamp-related fields anywhere in the sample
	hasTimestamp := strings.Contains(trimmed, `"timestamp"`)
	hasTime := strings.Contains(trimmed, `"time"`)
	hasTs := strings.Contains(trimmed, `"ts"`)
	hasAtTimestamp := strings.Contains(trimmed, `"@timestamp"`)
	hasInsertId := strings.Contains(trimmed, `"insertId"`)
	hasTextPayload := strings.Contains(trimmed, `"textPayload"`)

	result := hasTimestamp || hasTime || hasTs || hasAtTimestamp || hasInsertId || hasTextPayload

	return result
}

// isCSVContent checks if the sample appears to be a valid PostgreSQL CSV log.
// It verifies:
//  1. Minimum number of commas present
//  2. Can be parsed as CSV
//  3. Has minimum required fields
//  4. First field is a valid timestamp
func isCSVContent(sample string) bool {
	// Quick check: must have enough commas
	if strings.Count(sample, ",") < minCSVCommas {
		return false
	}

	// Try parsing as CSV
	r := csv.NewReader(strings.NewReader(sample))
	record, err := r.Read()
	if err != nil {
		return false
	}

	// Check field count
	if len(record) < minCSVFields {
		return false
	}

	// Validate timestamp format in first field
	firstField := strings.TrimSpace(record[0])
	return csvTimestampRegex.MatchString(firstField)
}

// isLogContent checks if the sample appears to be a PostgreSQL stderr/syslog format log.
// It tests the sample against multiple regex patterns that match various PostgreSQL
// log format variations (ISO timestamps, syslog format, epoch timestamps, etc.).
func isLogContent(sample string) bool {
	lines := strings.Split(sample, "\n")

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if matchesLogPattern(trimmed) {
			return true
		}
	}

	return false
}

// matchesLogPattern reports whether line matches any known stderr/syslog
// pattern (timestamp + severity). The patterns are anchored at the start.
func matchesLogPattern(line string) bool {
	for _, pattern := range logPatterns {
		if pattern.MatchString(line) {
			return true
		}
	}
	return false
}

// detectLeadingPrefix salvages logs whose custom log_line_prefix puts a
// constant literal before the timestamp (e.g. "T" ahead of %t), which shifts
// every line off the timestamp-anchored patterns. It returns the byte length
// of that shared prefix, or 0 when there is no consistent short prefix — so it
// only ever helps files isLogContent already rejected, never the normal path.
//
// A line "votes" for a prefix when a PostgreSQL timestamp sits at a small
// offset (>0) and the line stripped of that offset matches a real log pattern
// (timestamp + severity). If one prefix wins a strong majority of those votes,
// it is the log_line_prefix literal and its length is returned.
func detectLeadingPrefix(sample string) int {
	const maxPrefixLen = 16
	counts := map[string]int{}
	total := 0
	for _, line := range strings.Split(sample, "\n") {
		if line == "" {
			continue
		}
		loc := anyTimestampRegex.FindStringIndex(line)
		if loc == nil || loc[0] <= 0 || loc[0] > maxPrefixLen {
			continue
		}
		if !matchesLogPattern(line[loc[0]:]) {
			continue
		}
		counts[line[:loc[0]]]++
		total++
	}
	if total == 0 {
		return 0
	}
	bestPrefix, bestN := "", 0
	for p, n := range counts {
		if n > bestN {
			bestPrefix, bestN = p, n
		}
	}
	// Require a real consensus (>=90% of prefixed-log lines share it) and a
	// small absolute floor, so a text file with a few stray dates can't pass.
	if bestN >= 3 && bestN*100 >= total*90 {
		return len(bestPrefix)
	}
	return 0
}

// isBinaryContent checks if the sample contains non-printable characters
// that would indicate a binary (non-text) file.
//
// A file is considered binary if:
//  1. It contains null bytes (\x00)
//  2. More than 30% of characters are non-printable control characters
func isBinaryContent(sample string) bool {
	if len(sample) == 0 {
		return false
	}

	// Immediate rejection for null bytes
	if strings.Contains(sample, "\x00") {
		return true
	}

	// Count non-printable characters (excluding common whitespace)
	nonPrintable := 0
	for _, r := range sample {
		// ASCII control characters (< 32) except newline, carriage return, and tab
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			nonPrintable++
		}
	}

	// Check if ratio exceeds threshold
	ratio := float64(nonPrintable) / float64(len(sample))
	return ratio > binaryThreshold
}
