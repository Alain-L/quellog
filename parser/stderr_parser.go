// Package parser provides log file parsing for PostgreSQL logs.
package parser

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"
	"unsafe"
)

// scannerBuffer is the initial buffer size for reading log lines (4 MB).
// The scanner is configured to grow up to math.MaxInt32 if needed —
// PostgreSQL legitimately emits multi-MB STATEMENT lines (large IN
// clauses, COPY inline payloads, JSON blobs) and a hard cap caused
// silent truncation of the rest of the input.
const scannerBuffer = 4 * 1024 * 1024

// continuationPrefixes are the PostgreSQL secondary message types that follow
// a primary log entry (LOG, ERROR, etc.). These lines have their own timestamp
// and log_line_prefix in stderr format, but semantically belong to the previous
// entry and should not be counted as separate log entries.
var continuationPrefixes = []string{
	"DETAIL:",
	"HINT:",
	"CONTEXT:",
	"STATEMENT:",
	"QUERY:",
	"LOCATION:",
}

// preCollectorMessages are emitted before the logging collector starts.
// In syslog mode, these appear but don't exist in stderr logs.
// We skip them to maintain parity between formats.
var preCollectorMessages = []string{
	"redirecting log output to logging collector process",
}

// isContinuationMessage checks if a log message is a continuation of a previous entry.
func isContinuationMessage(message string) bool {
	if len(message) < 5 {
		return false
	}

	// Check for pre-collector messages (syslog-only, skip for parity)
	for _, skip := range preCollectorMessages {
		if strings.Contains(message, skip) {
			return true
		}
	}

	// Check for syslog line number pattern: [X-N] where N > 1
	if isSyslogContinuationLine(message) {
		return true
	}

	// Check against known continuation prefixes anywhere in the message
	for _, prefix := range continuationPrefixes {
		idx := strings.Index(message, prefix)
		if idx == -1 {
			continue
		}

		if idx == 0 {
			return true
		}

		if message[idx-1] == ' ' {
			return true
		}
	}
	return false
}

// StderrParser parses PostgreSQL logs in stderr/syslog format.
type StderrParser struct {
	prefixStructure *PrefixStructure // Detected prefix structure (nil if not detected or disabled)

	// prefixLen is the byte length of a constant literal that a custom
	// log_line_prefix places before the timestamp (e.g. "T" ahead of %t),
	// as detected by detectLeadingPrefix. Zero for standard logs. When set,
	// the parser strips it from lines that carry it (see stripLeadingPrefix),
	// leaving continuation lines — which lack the prefix — untouched.
	prefixLen int

	// scanBuf is the bufio.Scanner backing buffer, lazily allocated and
	// reused across parseReader calls on the same instance. The segment
	// and stream-chunk engines call parseReader hundreds of times per
	// input; a fresh 4 MB buffer per call was their top allocator.
	scanBuf []byte

	// scanBufInit overrides the INITIAL scanBuf size (bytes) when > 0; the
	// scanner's max token size stays math.MaxInt32, so a longer line still
	// grows the buffer on demand. The stream-chunk workers set a smaller
	// initial size than the 4 MB default: each in-flight worker holds one
	// buffer and their chunks are only a few MB, so 4 MB per worker was pure
	// RSS overhead for lines that are almost always a few KB.
	scanBufInit int
}

// scannerBuf returns the reusable scanner backing buffer, allocating it
// on first use.
func (p *StderrParser) scannerBuf() []byte {
	if p.scanBuf == nil {
		size := scannerBuffer
		if p.scanBufInit > 0 {
			size = p.scanBufInit
		}
		p.scanBuf = make([]byte, size)
	}
	return p.scanBuf
}

// stripLeadingPrefix removes the detected literal prefix from a line, but only
// when a timestamp actually follows it at that offset. Continuation lines
// (tab-indented message wrap, no prefix) fail the check and pass through
// unchanged, so the normal continuation handling still applies.
func (p *StderrParser) stripLeadingPrefix(entry []byte) []byte {
	n := p.prefixLen
	if n <= 0 || len(entry) < n+17 {
		return entry
	}
	if entry[n+4] == '-' && entry[n+7] == '-' && (entry[n+10] == ' ' || entry[n+10] == 'T') && entry[n+13] == ':' && entry[n+16] == ':' {
		return entry[n:]
	}
	return entry
}

// Parse reads a PostgreSQL stderr/syslog format log file and streams parsed entries.
func (p *StderrParser) Parse(filename string, out chan<- []LogEntry) error {
	file, err := os.Open(filename)
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", filename, err)
	}
	defer file.Close()

	// Detect syslog format from a 64 KB sample so we can route to the
	// per-PID syslog path before the prefix-structure scan starts.
	syslogFormat := detectSyslogFormatFromFile(file)
	if _, err := file.Seek(0, 0); err != nil {
		return fmt.Errorf("failed to seek to start: %w", err)
	}

	if syslogFormat != SyslogNone {
		return parseSyslogReader(WithProgress(file), syslogFormat, out)
	}

	// Try to detect prefix structure from a sample of lines
	p.detectPrefixStructure(file)

	// Reset file to beginning for actual parsing
	if _, err := file.Seek(0, 0); err != nil {
		return fmt.Errorf("failed to seek to start: %w", err)
	}

	// Large plain stderr files take the parallel segment path: segment
	// boundaries are computed with the same entry-start predicate the
	// sequential loop uses, so each segment is parsed by the unchanged
	// parseReader and the ordered re-emission reproduces the sequential
	// stream exactly. Syslog stays sequential (per-PID accumulation +
	// final sort are global), as do small files.
	// A detected leading prefix skips the parallel segment path: the
	// segment-boundary predicate is prefix-unaware, so a prefixed file
	// would waste a full boundary scan (finding none) before falling
	// back anyway — and any boundary it did find would spawn workers
	// that don't carry prefixLen. The prefix-aware sequential parseReader
	// is correct and prefixed files are a rare non-standard format.
	if p.prefixLen == 0 {
		if st, serr := file.Stat(); serr == nil && st.Size() >= stderrParallelMinSize {
			if workers := parallelWorkers(); workers >= 2 {
				return p.parseParallel(file, st.Size(), workers, out)
			}
		}
	}

	return p.parseReader(WithProgress(file), out)
}

// parseStream parses a non-seekable stderr stream sequentially. Like Parse
// does for a file, it routes a syslog stream to parseSyslogReader, which
// reassembles the [N-k] continuation lines per PID: parseReader alone leaves
// each of them as an entry of its own.
func (p *StderrParser) parseStream(r io.Reader, out chan<- []LogEntry) error {
	sample, full, err := sampleStream(r)
	if err != nil {
		return err
	}
	if f := detectSyslogFormat(sample); f != SyslogNone {
		return parseSyslogReader(full, f, out)
	}
	return p.parseReader(full, out)
}

// sampleStream reads the 64 KB head of a stream for format detection and
// returns it with a reader that replays it ahead of the remainder.
func sampleStream(r io.Reader) ([]byte, io.Reader, error) {
	sample := make([]byte, 64<<10)
	n, err := io.ReadFull(r, sample)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, nil, err
	}
	sample = sample[:n]
	return sample, io.MultiReader(bytes.NewReader(sample), r), nil
}

// detectSyslogFormatFromFile reads a 64 KB sample from the file (without
// consuming it for the caller — caller must seek back to 0 afterwards) and
// runs the same detection used by the mmap path. Returns SyslogNone if
// the input is plain stderr.
func detectSyslogFormatFromFile(f *os.File) SyslogFormat {
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	if n == 0 {
		return SyslogNone
	}
	return detectSyslogFormat(buf[:n])
}

// parseSyslogReader implements per-PID accumulation of multi-line syslog
// entries (the [N-X] continuation pattern). PostgreSQL backends emit a
// single LOG message split into [N-1], [N-2]... lines; multiple backends
// interleave their lines in the journal, so we can't merge by adjacency
// like the stderr path. This is a streaming port of parseMmapDataSyslog
// that consumes any io.Reader instead of a mmap region.
//
// Memory profile: entries accumulate per-PID until the next [N-1] for the
// same PID flushes them, then they queue in emissionOrder until EOF for
// timestamp-stable sorting. For typical PG logs the per-PID set is small
// (one entry per active backend) so the in-flight cost is bounded by the
// total entry count, not file size — same trade-off as the mmap path.
func parseSyslogReader(r io.Reader, format SyslogFormat, out chan<- []LogEntry) error {
	bs := NewBatchSender(out)
	defer bs.Flush()

	type pidEntry struct {
		lineNum int
		data    []byte
	}
	perPIDEntries := make(map[string]pidEntry)

	type orderedEntry struct {
		lineNum int
		entry   LogEntry
	}
	var emissionOrder []orderedEntry
	lineNum := 0

	parseLine := func(line string) (time.Time, string, bool) {
		switch format {
		case SyslogISO:
			return parseSyslogFormatISO(line)
		case SyslogRFC5424:
			return parseSyslogFormatRFC5424(line)
		default: // SyslogBSD
			return parseSyslogFormat(line)
		}
	}

	emit := func(pid string, ln int, entry []byte) {
		var ts time.Time
		var msg string
		switch format {
		case SyslogISO:
			ts, msg, _ = parseSyslogFormatISO(string(entry))
		case SyslogRFC5424:
			ts, msg, _ = parseSyslogFormatRFC5424(string(entry))
		default: // SyslogBSD
			ts, msg = parseStderrLineBytes(entry)
		}
		e := NewLogEntry(ts, msg, isContinuationMessage(msg))
		// The ISO and RFC 5424 messages have lost the syslog header, where
		// the backend PID is: the first bracket left is the line counter
		// ("[9-1]"), which NewLogEntry would take for it.
		e.PID = pid
		emissionOrder = append(emissionOrder, orderedEntry{lineNum: ln, entry: e})
	}

	scanner := bufio.NewScanner(skipBOM(r))
	buf := make([]byte, scannerBuffer)
	scanner.Buffer(buf, math.MaxInt32)

	for scanner.Scan() {
		lineNum++
		lineBytes := scanner.Bytes()
		if len(lineBytes) == 0 {
			continue
		}
		// rsyslog escapes a tab as #011: restore it, as syslog-ng writes
		// it, or the marker stays in the query text and its normalization.
		if bytes.Contains(lineBytes, []byte(syslogTabMarker)) {
			lineBytes = bytes.ReplaceAll(lineBytes, []byte(syslogTabMarker), []byte{'\t'})
		}
		lineStr := string(lineBytes)
		_, message, ok := parseLine(lineStr)
		if !ok {
			continue
		}
		pid := extractSyslogPID(lineStr)
		if pid == "" {
			// No PID — emit as standalone (cannot accumulate per-PID)
			ts2, msg2, _ := parseLine(lineStr)
			emissionOrder = append(emissionOrder, orderedEntry{
				lineNum: lineNum,
				entry:   NewLogEntry(ts2, msg2, isContinuationMessage(msg2)),
			})
			continue
		}

		if isSyslogContinuationLine(message) {
			if pe, exists := perPIDEntries[pid]; exists && len(pe.data) > 0 {
				content := extractSyslogContinuationContent(message)
				if content != "" {
					pe.data = append(pe.data, ' ')
					pe.data = append(pe.data, content...)
					perPIDEntries[pid] = pe
				}
			}
			continue
		}

		// New entry [N-1]: flush this PID's previous entry, then start fresh.
		if pe, exists := perPIDEntries[pid]; exists && len(pe.data) > 0 {
			emit(pid, pe.lineNum, pe.data)
		}
		perPIDEntries[pid] = pidEntry{lineNum: lineNum, data: append([]byte(nil), lineBytes...)}
	}

	if err := scanner.Err(); err != nil {
		return err
	}

	for pid, pe := range perPIDEntries {
		if len(pe.data) > 0 {
			emit(pid, pe.lineNum, pe.data)
		}
	}

	sort.SliceStable(emissionOrder, func(i, j int) bool {
		ei, ej := emissionOrder[i], emissionOrder[j]
		if !ei.entry.Timestamp.Equal(ej.entry.Timestamp) {
			return ei.entry.Timestamp.Before(ej.entry.Timestamp)
		}
		return ei.lineNum < ej.lineNum
	})
	for _, e := range emissionOrder {
		bs.Send(e.entry)
	}
	return nil
}

// parseReader runs the stderr parsing logic against any io.Reader.
//
// Same shape as parseFromBytes (the byte-driven path used by WASM),
// just fed by a bufio.Scanner because we work off an io.Reader. We
// stay in []byte the entire hot loop:
//   - scanner.Bytes() instead of scanner.Text() (no string per line)
//   - currentEntry is a reusable []byte cleared via [:0] (no strings.Builder)
//   - parseEntryFromBytes drives the byte-level fast path for the
//     standard "YYYY-MM-DD HH:MM:SS" stderr shape
//
// Profile on B.log went from 270 MB total alloc to ~115 MB by removing
// scanner.Text + the strings.Builder accumulator. Wall stays the same
// on the GC path; the win is for gc=leaking (TinyGo) where every alloc
// stays live until process exit.
func (p *StderrParser) parseReader(r io.Reader, out chan<- []LogEntry) error {
	bs := NewBatchSender(out)
	defer bs.Flush()

	scanner := bufio.NewScanner(skipBOM(r))
	scanner.Buffer(p.scannerBuf(), math.MaxInt32)

	currentEntry := make([]byte, 0, 8192)

	// pgBackRest lines in this stream (archive_command or restore_command
	// output, or pgBackRest's own log) are carved out by pgbrCarveOutLine,
	// shared with parseFromBytes.
	var carveOut pgbrCarveOut
	hooks := &carveHooks{
		bs:      bs,
		parsePG: p.parseEntryFromBytes,
		detachPG: func() []byte {
			b := bytes.Clone(currentEntry)
			currentEntry = currentEntry[:0]
			return b
		},
		restorePG: func(b []byte) {
			currentEntry = append(currentEntry[:0], b...)
		},
		peekPG: func() []byte { return currentEntry },
	}
	hooks.emitPG = func() {
		carveOut.sendPG(hooks, currentEntry)
		currentEntry = currentEntry[:0]
	}

	for scanner.Scan() {
		lineBytes := scanner.Bytes()

		if idx := bytesIndex(lineBytes, []byte(syslogTabMarker)); idx != -1 {
			newLine := make([]byte, 1+len(lineBytes)-idx-len(syslogTabMarker))
			newLine[0] = ' '
			copy(newLine[1:], lineBytes[idx+len(syslogTabMarker):])
			lineBytes = newLine
		}

		leadingSpace := len(lineBytes) > 0 && (lineBytes[0] == ' ' || lineBytes[0] == '\t')
		stripped := p.stripLeadingPrefix(lineBytes)

		if pgbrCarveOutLine(&carveOut, hooks, lineBytes, stripped) {
			continue
		}

		isContinuation := leadingSpace

		if !isContinuation && len(currentEntry) > 0 {
			if !hasTimestampBytes(stripped) {
				isContinuation = true
			}
		}

		if isContinuation {
			if len(currentEntry) > 0 {
				currentEntry = append(currentEntry, ' ')
			}
			currentEntry = append(currentEntry, trimSpaceBytes(lineBytes)...)
		} else {
			if len(currentEntry) > 0 {
				timestamp, message := p.parseEntryFromBytes(currentEntry)
				if !timestamp.IsZero() {
					bs.Send(NewLogEntry(timestamp, message, isContinuationMessage(message)))
				}
				currentEntry = currentEntry[:0]
			}
			currentEntry = append(currentEntry[:0], lineBytes...)
		}
	}

	carveOut.finish(hooks)

	if err := scanner.Err(); err != nil {
		return err
	}
	return nil
}

// parseFromBytes parses stderr log data directly from a byte slice.
// parseFromBytes parses log content from a stable byte slice (caller
// guarantees the slice outlives all emitted LogEntries — true for the
// WASM path where data comes from JS and stays alive for the whole call).
//
// Zero-copy strategy: for the common case of single-line entries (no
// DETAIL/HINT/STATEMENT continuation), the message is exposed via
// unsafe.String pointing directly into `data` — no string allocation,
// no copy. Only entries with continuations fall back to the buffered
// concat path, which is rare on real logs.
func (p *StderrParser) parseFromBytes(data []byte, out chan<- []LogEntry) error {
	bs := NewBatchSender(out)
	defer bs.Flush()

	// currentEntry is only populated when an entry has continuations
	// (lazy copy on first continuation). For single-line entries we
	// keep the bounds (entryStart, entryEnd) and zero-copy the slice.
	var currentEntry []byte
	currentEntry = make([]byte, 0, 8192)

	dataLen := len(data)
	lineStart := 0
	entryStart := -1 // start offset of the current entry's first line in `data`
	entryEnd := -1   // end offset (exclusive) of the current entry's first line in `data`
	hasCont := false // continuations seen for the current entry

	// See parseReader. Declared before emit, which keeps lastKnownTS current.
	var carveOut pgbrCarveOut

	emit := func() {
		var entryBytes []byte
		if hasCont {
			entryBytes = currentEntry
		} else if entryStart >= 0 {
			entryBytes = data[entryStart:entryEnd]
		} else {
			return
		}
		timestamp, message := p.parseEntryFromBytesZ(entryBytes, !hasCont)
		carveOut.sendDated(bs, timestamp, message)
	}

	clearEntry := func() {
		hasCont = false
		currentEntry = currentEntry[:0]
		entryStart = -1
		entryEnd = -1
	}
	hooks := &carveHooks{
		bs:      bs,
		parsePG: p.parseEntryFromBytes,
		emitPG: func() {
			if entryStart >= 0 || hasCont {
				emit()
			}
			clearEntry()
		},
		detachPG: func() []byte {
			var b []byte
			if hasCont {
				b = bytes.Clone(currentEntry)
			} else if entryStart >= 0 {
				b = bytes.Clone(data[entryStart:entryEnd])
			}
			clearEntry()
			return b
		},
		restorePG: func(b []byte) {
			clearEntry()
			if len(b) > 0 {
				currentEntry = append(currentEntry, b...)
				hasCont = true
			}
		},
		peekPG: func() []byte {
			if hasCont {
				return currentEntry
			}
			if entryStart >= 0 {
				return data[entryStart:entryEnd]
			}
			return nil
		},
		skipEmpty: true,
	}

	for i := 0; i <= dataLen; i++ {
		if i < dataLen && data[i] != '\n' {
			continue
		}

		lineEnd := i
		if lineEnd > lineStart && data[lineEnd-1] == '\r' {
			lineEnd--
		}

		lineBytes := data[lineStart:lineEnd]
		origLineStart := lineStart
		origLineEnd := lineEnd
		lineStart = i + 1

		if len(lineBytes) == 0 {
			if carveOut.inPgbr && i < dataLen {
				carveOut.blank++
			}
			continue
		}

		// Syslog tab marker stripping rewrites the line into a fresh
		// buffer — those bytes don't exist in `data`, so this entry
		// can't use the zero-copy path.
		syslogStripped := false
		if idx := bytesIndex(lineBytes, []byte(syslogTabMarker)); idx != -1 {
			newLine := make([]byte, 1+len(lineBytes)-idx-len(syslogTabMarker))
			newLine[0] = ' '
			copy(newLine[1:], lineBytes[idx+len(syslogTabMarker):])
			lineBytes = newLine
			syslogStripped = true
		}

		leadingSpace := len(lineBytes) > 0 && (lineBytes[0] == ' ' || lineBytes[0] == '\t')
		stripped := p.stripLeadingPrefix(lineBytes)

		if pgbrCarveOutLine(&carveOut, hooks, lineBytes, stripped) {
			continue
		}

		isContinuation := leadingSpace

		if !isContinuation && (entryStart >= 0 || hasCont || len(currentEntry) > 0) {
			if !hasTimestampBytes(stripped) {
				isContinuation = true
			}
		}

		if isContinuation {
			// Lazy materialize the previous entry's bytes into
			// currentEntry on first continuation, then append.
			if !hasCont {
				if entryStart >= 0 {
					currentEntry = append(currentEntry[:0], data[entryStart:entryEnd]...)
				} else {
					currentEntry = currentEntry[:0]
				}
				hasCont = true
			}
			if len(currentEntry) > 0 {
				currentEntry = append(currentEntry, ' ')
			}
			currentEntry = append(currentEntry, trimSpaceBytes(lineBytes)...)
		} else {
			// Emit previous entry if any.
			if entryStart >= 0 || hasCont {
				emit()
			}
			// Start a new entry.
			hasCont = false
			currentEntry = currentEntry[:0]
			if syslogStripped {
				// Syslog-stripped lines are in a fresh buffer, not
				// in `data` — fall back to the copy path immediately.
				entryStart = -1
				entryEnd = -1
				currentEntry = append(currentEntry[:0], lineBytes...)
				hasCont = true
			} else {
				entryStart = origLineStart
				entryEnd = origLineEnd
			}
		}
	}

	carveOut.finish(hooks)

	return nil
}

// parseEntryFromBytesZ parses an entry's bytes and returns the message.
// When zeroCopy is true, the returned string is a zero-copy view into
// the bytes (caller must guarantee the bytes outlive the string).
func (p *StderrParser) parseEntryFromBytesZ(entry []byte, zeroCopy bool) (time.Time, string) {
	if p.prefixLen > 0 {
		entry = p.stripLeadingPrefix(entry)
	}
	n := len(entry)
	if n >= 20 && entry[4] == '-' && entry[7] == '-' && entry[10] == ' ' && entry[13] == ':' && entry[16] == ':' {
		if timestamp, msgOffset, ok := parseStderrFormatFromBytes(entry); ok {
			if msgOffset >= n {
				return timestamp, ""
			}
			msgBytes := entry[msgOffset:]
			if zeroCopy {
				return timestamp, unsafeBytesToString(msgBytes)
			}
			return timestamp, string(msgBytes)
		}
	}

	// Slow path (RDS/Azure/syslog formats and edge cases): the
	// normalization step already allocates, so zero-copy is moot here.
	entryStr := string(entry)
	normalizedEntry := p.normalizeEntryBeforeParsing(entryStr)
	return parseStderrLine(normalizedEntry)
}

// unsafeBytesToString returns a zero-copy string header pointing at b.
// The Go GC traces the string's data pointer back to b's backing array,
// so the array stays live as long as the returned string is reachable.
// Caller must NOT mutate b after this call.
func unsafeBytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func (p *StderrParser) parseEntryFromBytes(entry []byte) (time.Time, string) {
	if p.prefixLen > 0 {
		entry = p.stripLeadingPrefix(entry)
	}
	n := len(entry)
	if n >= 20 && entry[4] == '-' && entry[7] == '-' && entry[10] == ' ' && entry[13] == ':' && entry[16] == ':' {
		if timestamp, msgOffset, ok := parseStderrFormatFromBytes(entry); ok {
			if msgOffset >= n {
				return timestamp, ""
			}
			return timestamp, string(entry[msgOffset:])
		}
	}

	entryStr := string(entry)
	normalizedEntry := p.normalizeEntryBeforeParsing(entryStr)
	return parseStderrLine(normalizedEntry)
}

// isCloudFormatLine reports whether the line begins with a cloud-provider
// log prefix (AWS RDS / Aurora / Azure): an ISO date-time + uppercase TZ
// followed immediately by `:` or `-` instead of a space. The cheap byte
// check lets us bypass the stderr normalizer for these lines.
func isCloudFormatLine(line string) bool {
	n := len(line)
	if n < 24 ||
		line[4] != '-' || line[7] != '-' ||
		line[10] != ' ' ||
		line[13] != ':' || line[16] != ':' ||
		line[19] != ' ' {
		return false
	}
	tzStart := 20
	i := tzStart
	for i < n && line[i] >= 'A' && line[i] <= 'Z' {
		i++
	}
	tzLen := i - tzStart
	if tzLen < 2 || tzLen > 5 || i >= n {
		return false
	}
	return line[i] == ':' || line[i] == '-'
}

func hasTimestampBytes(line []byte) bool {
	n := len(line)
	if n < 15 {
		return false
	}
	// Stderr format or syslog ISO (T separator at offset 10).
	if n >= 19 && line[4] == '-' && line[7] == '-' && (line[10] == ' ' || line[10] == 'T') {
		return true
	}
	if line[3] == ' ' && line[6] == ' ' && line[9] == ':' {
		return true
	}
	if line[0] == '<' {
		return true
	}
	return false
}

func trimSpaceBytes(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r') {
		end--
	}
	return b[start:end]
}

func bytesIndex(s, sep []byte) int {
	n := len(sep)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-n; i++ {
		if s[i] == sep[0] {
			match := true
			for j := 1; j < n; j++ {
				if s[i+j] != sep[j] {
					match = false
					break
				}
			}
			if match {
				return i
			}
		}
	}
	return -1
}

func parseStderrLine(line string) (time.Time, string) {
	if timestamp, message, ok := parseStderrFormat(line); ok {
		return timestamp, message
	}
	if timestamp, message, ok := parseRDSFormat(line); ok {
		return timestamp, message
	}
	if timestamp, message, ok := parseAzureFormat(line); ok {
		return timestamp, message
	}
	if timestamp, message, ok := parseSyslogFormat(line); ok {
		return timestamp, message
	}
	if timestamp, message, ok := parseSyslogFormatISO(line); ok {
		return timestamp, message
	}
	if timestamp, message, ok := parseSyslogFormatRFC5424(line); ok {
		return timestamp, message
	}
	return time.Time{}, line
}

func parseStderrFormat(line string) (time.Time, string, bool) {
	n := len(line)
	if n < 20 || line[4] != '-' || line[7] != '-' || line[10] != ' ' || line[13] != ':' || line[16] != ':' {
		return time.Time{}, "", false
	}

	spaceAfterTime := 19
	if line[spaceAfterTime] != ' ' {
		i := 19
		for i < n && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		if i >= n {
			return time.Time{}, "", false
		}
		spaceAfterTime = i
	}

	i := spaceAfterTime + 1
	for i < n && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	tzStart := i
	for i < n && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	tzEnd := i
	if tzEnd <= tzStart {
		return time.Time{}, "", false
	}

	// Fast path mirrors parseStderrFormatFromBytes — see there.
	t, ok := fastParsePGTimestamp(line, tzStart, tzEnd)
	if !ok {
		timestampStr := line[:tzEnd]
		var err error
		t, err = parseTime("2006-01-02 15:04:05.999 MST", timestampStr)
		if err != nil {
			t, err = parseTime("2006-01-02 15:04:05 MST", timestampStr)
			if err != nil {
				return time.Time{}, "", false
			}
		}
	}

	for i < n && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	message := ""
	if i < n {
		message = line[i:]
	}
	return t, message, true
}

func parseStderrFormatFromBytes(line []byte) (time.Time, int, bool) {
	n := len(line)
	if n < 20 || line[4] != '-' || line[7] != '-' || line[10] != ' ' || line[13] != ':' || line[16] != ':' {
		return time.Time{}, 0, false
	}

	spaceAfterTime := 19
	if line[spaceAfterTime] != ' ' {
		i := 19
		for i < n && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		if i >= n {
			return time.Time{}, 0, false
		}
		spaceAfterTime = i
	}

	i := spaceAfterTime + 1
	for i < n && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	tzStart := i
	for i < n && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	tzEnd := i
	if tzEnd <= tzStart {
		return time.Time{}, 0, false
	}

	// Fast path: decode the canonical PG timestamp in place — no
	// intermediate string, no time.Parse. Falls back to the layout-
	// based path for anything it does not recognize (numeric offsets,
	// exotic fractions) so behavior stays identical.
	t, ok := fastParsePGTimestamp(line, tzStart, tzEnd)
	if !ok {
		timestampStr := string(line[:tzEnd])
		var err error
		t, err = parseTime("2006-01-02 15:04:05.999 MST", timestampStr)
		if err != nil {
			t, err = parseTime("2006-01-02 15:04:05 MST", timestampStr)
			if err != nil {
				return time.Time{}, 0, false
			}
		}
	}

	for i < n && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return t, i, true
}

func (p *StderrParser) detectPrefixStructure(f io.Reader) {
	const sampleSize = 50
	scanner := bufio.NewScanner(f)
	buf := make([]byte, scannerBuffer)
	scanner.Buffer(buf, math.MaxInt32)

	var lines []string
	for scanner.Scan() && len(lines) < sampleSize {
		line := scanner.Text()
		if idx := strings.Index(line, syslogTabMarker); idx != -1 {
			line = " " + line[idx+len(syslogTabMarker):]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) >= 10 {
		p.prefixStructure = AnalyzePrefixes(lines, sampleSize)
	}
}

func (p *StderrParser) normalizeEntryBeforeParsing(line string) string {
	if p.prefixStructure == nil {
		return line
	}
	// Cloud-provider formats (AWS RDS, Aurora, Azure) put metadata directly
	// after the timezone with a `:` or `-` separator instead of a space:
	//   2025-11-23 11:04:24 UTC:[local]:user@db:[pid]:LOG: ...
	//   2024-01-15 10:00:01 UTC-session_id-LOG: ...
	// parseRDSFormat / parseAzureFormat already extract user/db/host from
	// these lines correctly. Running our stderr-tuned normalizer on them
	// strips the timestamp (the matched prefix starts at offset 0, so
	// timestampPart below is empty) and drops the entry. Skip normalization.
	if isCloudFormatLine(line) {
		return line
	}
	if strings.Contains(line, ":") && len(line) > 30 {
		parts := strings.SplitN(line, ":", 4)
		if len(parts) >= 3 && strings.Contains(parts[2], "@") {
			return line
		}
	}
	if len(line) > 25 && line[19] == ' ' {
		for i := 20; i < len(line) && i < 30; i++ {
			if line[i] == '-' && i+10 < len(line) {
				sessionPart := line[i+1 : i+10]
				if strings.ContainsAny(sessionPart, "0123456789abcdefABCDEF") {
					return line
				}
			}
		}
	}

	metadata := ExtractMetadataFromLine(line, p.prefixStructure)
	if metadata == nil || (metadata.User == "" && metadata.Database == "" && metadata.Application == "" && metadata.Host == "") {
		return line
	}

	prefixStart := strings.Index(line, metadata.Prefix)
	if prefixStart == -1 {
		return line
	}

	timestampPart := line[:prefixStart]
	var normalized strings.Builder
	normalized.WriteString(timestampPart)

	if metadata.User != "" && metadata.User != "[unknown]" {
		normalized.WriteString("user=")
		normalized.WriteString(metadata.User)
		normalized.WriteString(" ")
	}
	if metadata.Database != "" && metadata.Database != "[unknown]" {
		normalized.WriteString("db=")
		normalized.WriteString(metadata.Database)
		normalized.WriteString(" ")
	}
	if metadata.Application != "" && metadata.Application != "[unknown]" {
		normalized.WriteString("app=")
		normalized.WriteString(metadata.Application)
		normalized.WriteString(" ")
	}
	if metadata.Host != "" && metadata.Host != "[unknown]" {
		normalized.WriteString("host=")
		normalized.WriteString(metadata.Host)
		normalized.WriteString(" ")
	}
	normalized.WriteString(metadata.Message)
	return normalized.String()
}
