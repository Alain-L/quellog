// Package cmd implements the command-line interface for quellog.
package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Alain-L/quellog/analysis"
	"github.com/Alain-L/quellog/output"
	"github.com/Alain-L/quellog/parser"

	"github.com/spf13/cobra"
)

// executeParsing is the main execution function for the root command.
// It orchestrates the entire log processing pipeline:
//  1. Collect input files
//  2. Parse time filters and validate options
//  3. Parse log files in parallel (streaming)
//  4. Filter log entries based on criteria
//  5. Analyze and output results
//
// Returns an error so cobra (and ultimately Execute()) can decide how to
// surface the failure. In follow mode, per-cycle errors are logged but
// do not stop the loop — the only thing that exits the loop is a signal
// (delivered via cmd.Context() cancellation, set up in Execute()).
func executeParsing(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	// Flag-combination constraints are static (flag-only), so validate them
	// once here. In follow mode the per-cycle error is logged and the loop
	// continues; if these checks lived only inside the cycle, an invalid combo
	// (e.g. --open --follow, --follow --split) would be re-reported every tick
	// forever instead of failing cleanly with a non-zero exit.
	if err := validateFlagCombinations(); err != nil {
		return err
	}

	// The analysis logs through a handler that does not repeat a notice: a
	// file's format can be detected more than once in a run (the sharding
	// gate samples it again), and --follow reads the same files every cycle.
	// The follow loop's own lines go through the plain logger, so each cycle
	// still says it is done.
	plain := slog.Default()
	slog.SetDefault(slog.New(newOnceHandler(plain.Handler())))
	defer slog.SetDefault(plain)

	if !followFlag {
		return runAnalysisCycle(ctx, args)
	}

	// Apply default time window for follow mode if none specified
	if lastFlag == "" && beginTime == "" && endTime == "" && windowFlag == "" {
		lastFlag = "24h"
		slog.Info("no time filter specified for follow mode, defaulting to --last 24h")
	}

	// --follow --split --last keeps the periods the log has moved past from
	// one cycle to the next (see splitFollow).
	if splitFlag != "" && lastFlag != "" {
		splitState = newSplitFollow()
		defer func() { splitState = nil }()
	}

	// Follow mode implementation.
	plain.Info("entering follow mode", "interval", intervalFlag)

	ticker := time.NewTicker(intervalFlag)
	defer ticker.Stop()

	// In follow mode, errors are non-fatal — log them and wait for the next
	// tick so transient failures (file rotated, no entries in the window,
	// disk briefly full) do not kill the long-running process. A cycle that
	// succeeds says so in one line: the detection notices are not repeated.
	runCycle := func() {
		start := time.Now()
		if err := runAnalysisCycle(ctx, args); err != nil {
			// Stopping --follow in the middle of a cycle is no failure.
			if !errors.Is(err, errInterrupted) {
				plain.Error("analysis cycle failed", "err", err)
			}
			return
		}
		plain.Info("cycle done", "duration", time.Since(start).Round(time.Millisecond))
	}

	// Run first cycle immediately.
	runCycle()

	for {
		select {
		case <-ticker.C:
			runCycle()
		case <-ctx.Done():
			plain.Info("stopping follow mode")
			return nil
		}
	}
}

// runAnalysisCycle executes a single parsing and analysis pass.
func runAnalysisCycle(ctx context.Context, args []string) error {
	// Investigation hook: when QUELLOG_HEAP_SNAPSHOTS is set, dump heap
	// pprof + MemStats at fixed intervals so we can audit memory growth
	// trajectory through the parse. No-op otherwise.
	defer startHeapSnapshots()()

	startTime := time.Now()

	// Step 1: Collect log files from arguments
	allFiles := collectFiles(args)
	if len(allFiles) == 0 {
		slog.Info("no log files found, exiting")
		return nil
	}

	// Pre-validate stdin usage so we fail fast (and never from inside a
	// goroutine) if the user mixed "-" with regular files.
	if err := validateStdinUsage(allFiles); err != nil {
		return err
	}

	// Step 2: Validate and parse time filter options
	if err := validateTimeFilters(); err != nil {
		return err
	}

	var beginT, endT time.Time
	var err error
	if lastFlag != "" {
		// --last takes precedence and sets both begin and end
		beginT, endT, err = parseLast(lastFlag)
		if err != nil {
			return err
		}
	} else {
		// Parse --begin and --end normally
		beginT, endT, err = parseDateTimes(beginTime, endTime)
		if err != nil {
			return err
		}
		windowDur, err := parseWindow(windowFlag)
		if err != nil {
			return err
		}
		beginT, endT = applyTimeWindow(beginT, endT, windowDur)
	}

	// Partition inputs by detected format. pgBouncer logs (always their
	// own files — a separate daemon) are analyzed on a separate track so a
	// mixed batch produces the PostgreSQL report plus a pgBouncer section,
	// instead of silently feeding one analyzer the other's lines.
	allFiles, pgbFiles := partitionInputsByFormat(allFiles)

	// Track whether at least one input parsed successfully, across every
	// track. The async parsers are fire-and-forget: errors get logged
	// inside, and if nothing comes out we surface a single clean error
	// here at the end.
	var parsedAny atomic.Bool

	// --split partitions PostgreSQL logs by time into per-period reports;
	// it has no meaning for pgBouncer telemetry. Reject the combination
	// rather than silently dropping the pgBouncer data — on a pure
	// pgBouncer run too, where there is nothing left to split.
	if len(pgbFiles) > 0 && splitFlag != "" {
		return fmt.Errorf("--split is not supported with pgBouncer logs; analyze the pgBouncer logs separately")
	}

	// --pgbouncer-detail: the detailed pooler report alone; the pooler
	// track needs nothing from the others. The PostgreSQL track does not
	// run, so the pooler track reports every message of the archives they
	// share, and an input it cannot open is still said.
	var pgb []analysis.PgBouncerMetrics
	if pgbouncerDetailFlag {
		for _, f := range allFiles {
			if f == "-" {
				continue
			}
			if fh, err := os.Open(f); err != nil {
				slog.Error("cannot open file", "file", f, "err", err)
			} else {
				fh.Close()
			}
		}
		pgb = computePgBouncerMetrics(ctx, pgbFiles, nil, beginT, endT, &parsedAny)
		return renderPgBouncerDetail(pgb, startTime, calculateTotalFileSize(pgbFiles))
	}
	// pgBouncer metrics, when any pgBouncer file is present. Its own parse
	// pass (pgBouncer logs are small; no progress bar needed).
	if len(pgbFiles) > 0 {
		pgb = computePgBouncerMetrics(ctx, pgbFiles, allFiles, beginT, endT, &parsedAny)
	}

	// Pure pgBouncer run: no other file at all. The pooler report goes
	// through the shared renderer with an empty PostgreSQL payload, so -o,
	// multi-format export and every export format behave exactly as they
	// do for PostgreSQL. The query-oriented flags (--sql-detail,
	// --event-detail, …) have nothing to report on pooler telemetry and are
	// ignored in favour of the pooler report.
	if len(allFiles) == 0 {
		if len(pgb) == 0 {
			return errNoPgBouncerEntries
		}
		if len(eventDetailFlag) > 0 {
			return writeEventDetails(analysis.AggregatedMetrics{PgBouncer: pgb}, nil, poolerEntries(pgb), time.Since(startTime), calculateTotalFileSize(pgbFiles))
		}
		return renderReport(analysis.AggregatedMetrics{}, nil, pgb, true, nil, args, calculateTotalFileSize(pgbFiles), time.Since(startTime))
	}

	// With pooler files in the run, an archive may hold both kinds of log:
	// the PostgreSQL track reads its PostgreSQL members only.
	track := parser.AllMembers
	if len(pgbFiles) > 0 {
		track = parser.PostgresMembers
	}

	// Calculate total file size for throughput reporting: every input once,
	// an archive read by both tracks included.
	totalFileSize := calculateTotalFileSize(distinctFiles(allFiles, pgbFiles))

	// The pgBackRest observer receives the lines the stderr parser carves
	// out of every input, and the PostgreSQL archiving failures (see
	// analysis.AggregateMetricsObserved). Only the full report shows it;
	// --split periods are PostgreSQL's alone.
	var pgbr *analysis.PgBackRestAnalyzer
	if splitFlag == "" {
		pgbr = analysis.NewPgBackRestAnalyzer()
		pgbr.SetTimeWindow(beginT, endT)
	}

	// Patroni logs take their own track; the PostgreSQL pipeline below gets
	// the rest, possibly nothing.
	pgFiles, patroniFiles := splitPatroniInputs(allFiles)
	var patroniReport *analysis.PatroniMetrics
	if len(patroniFiles) > 0 {
		if splitFlag != "" {
			return fmt.Errorf("--split does not apply to Patroni logs")
		}
		patroniReport = computePatroniMetrics(ctx, patroniFiles, beginT, endT)
		allFiles = pgFiles
	}

	// Step 3: Set up streaming pipeline
	rawLogs := make(chan []parser.LogEntry, 64)

	// Optional progress indicator on stderr (large input + TTY + text
	// output). nil here is a no-op for all bar methods. Reset the
	// parser-side counters so a follow-mode cycle doesn't show
	// cumulative numbers from a previous run.
	parser.ResetParsedEntries()
	parser.ResetCurrentFileProgress()
	pb := newProgressBar(calculateTotalFileSize(allFiles)) // PostgreSQL files only
	pb.Start()
	defer pb.Finish()

	// --follow --split: read again only what may hold the running period,
	// from its start on (see splitFollow).
	lowerT := beginT
	if splitState != nil {
		interval, err := parseDuration(splitFlag)
		if err != nil || interval <= 0 {
			return fmt.Errorf("invalid --split interval %q (use e.g. 1d, 3h, 5m): %v", splitFlag, err)
		}
		allFiles = splitState.filesToRead(allFiles)
		lowerT = splitState.lowerBound(beginT, interval)
	}

	// Launch parallel file parsing (PostgreSQL track).
	go parseFilesAsync(ctx, allFiles, rawLogs, &parsedAny, pb, track)
	if splitState != nil {
		observed := make(chan []parser.LogEntry, 64)
		go splitState.observe(rawLogs, observed)
		rawLogs = observed
	}

	// Step 4: Apply filters (skip channel hop when no filters are active)
	filters := buildLogFilters(lowerT, endT)
	var analyzeInput <-chan []parser.LogEntry
	if filters.IsEmpty() {
		analyzeInput = rawLogs
	} else {
		filteredLogs := make(chan []parser.LogEntry, 64)
		go parser.FilterStream(ctx, rawLogs, filteredLogs, filters)
		analyzeInput = filteredLogs
	}

	// Analysis PID-shard count: > 1 only for large, uncompressed plain
	// stderr. Decide it from the EXPANDED file list (allFiles), not the raw
	// args: a directory or glob argument stats to a tiny inode, which would
	// always fall below the size gate and silently disable sharding for
	// `quellog /var/log/postgresql/`. The expanded files carry the real
	// bytes the analysis stage will process. Computed once and threaded into
	// every metrics build below.
	workers := shardWorkers(allFiles)

	// Step 5: Process and output results based on flags. pgb carries the
	// optional pgBouncer section appended to the report (nil for a pure
	// PostgreSQL run).
	if err := processAndOutput(ctx, analyzeInput, startTime, totalFileSize, args, workers, pb, pgbr, patroniReport, pgb); err != nil {
		return err
	}

	// A file that parsed partially before erroring (e.g. a truncated gzip
	// stream) still produced usable entries; ParsedEntries() catches that case
	// so we don't claim "no files could be parsed" after already emitting an
	// analysis for the recovered data.
	if !parsedAny.Load() && parser.ParsedEntries() == 0 && patroniReport == nil && (splitState == nil || len(splitState.closed) == 0) {
		return fmt.Errorf("no files could be parsed: check that files exist, are readable, and in a supported format")
	}
	return nil
}

// isDetectionError reports whether err is a format-detection failure the parser
// layer already logged with specifics, so parseFilesAsync doesn't double-log it.
func isDetectionError(err error) bool {
	return errors.Is(err, parser.ErrFileEmpty) ||
		errors.Is(err, parser.ErrBinaryFile) ||
		errors.Is(err, parser.ErrInvalidFormat) ||
		errors.Is(err, parser.ErrUnknownFormat) ||
		errors.Is(err, parser.ErrCompressionFailed)
}

// validateStdinUsage rejects mixing "-" (stdin) with regular file arguments.
func validateStdinUsage(files []string) error {
	hasStdin := false
	hasRegular := false
	for _, f := range files {
		if f == "-" {
			hasStdin = true
		} else {
			hasRegular = true
		}
	}
	if hasStdin && hasRegular {
		return fmt.Errorf("cannot mix stdin (-) with file arguments")
	}
	return nil
}

// parseFilesAsync reads log files in parallel and sends entries to the channel.
// It determines the optimal number of workers based on file count and CPU cores.
// On per-file failure, errors are logged via slog (the autodetect/parser layer
// already logs specific details). The caller observes overall success through
// the parsedAny flag and the channel closing.
//
// Special handling: if "-" is in the files list, it reads from stdin. The
// caller must ensure stdin is not mixed with regular files (see
// validateStdinUsage).
func parseFilesAsync(ctx context.Context, files []string, out chan<- []parser.LogEntry, parsedAny *atomic.Bool, pb *progressBar, track parser.ArchiveTrack) {
	defer close(out)

	// Special case: stdin (caller has validated it is not mixed)
	if len(files) == 1 && files[0] == "-" {
		out <- []parser.LogEntry{parser.PgBackRestSourceMarker("-", false)}
		if err := parser.ParseStdin(out); err != nil {
			slog.Error("failed to parse from stdin", "err", err)
			return
		}
		parsedAny.Store(true)
		return
	}

	numWorkers := determineWorkerCount(files)

	// fileSize is captured per file so the progress bar can advance after
	// each ParseFile completes — the parser layer doesn't expose a
	// finer-grained cursor today, so multi-file rotations get smooth
	// progress while a single huge file jumps from 0% to 100% at the end.
	fileSize := func(path string) int64 {
		st, err := os.Stat(path)
		if err != nil {
			return 0
		}
		return st.Size()
	}

	if numWorkers == 1 {
		// Single file: no need for worker pool
		for _, file := range files {
			if ctx.Err() != nil {
				return
			}
			parser.ResetCurrentFileProgress()
			out <- []parser.LogEntry{parser.PgBackRestSourceMarker(file, false)}
			if err := parser.ParseFileTrack(file, out, track); err != nil {
				// Detection failures are already logged with specifics; surface
				// parse-stage failures (e.g. a stream that truncated mid-file)
				// since those leave partial output.
				if !isDetectionError(err) {
					slog.Warn("file parsing ended early; output may be partial", "file", file, "err", err)
				}
				continue
			}
			// Reset the in-flight cursor to 0 before crediting the
			// completed file size to bytesDone — otherwise the bar
			// renders done = bytesDone + lingering cursor (= 2x file).
			parser.ResetCurrentFileProgress()
			pb.AddBytes(fileSize(file))
			parsedAny.Store(true)
		}
		return
	}

	// Multiple files: worker pool with an ordered per-file fan-in, the same
	// pattern as the in-file segment fan-ins (stderr/CSV/JSON). Workers
	// claim file indices in list order and parse each file into its own
	// bounded queue; the drain below forwards the queues in file order.
	// Without this, all workers pushed into the shared out channel and the
	// files interleaved non-deterministically, which shuffled Seq stamping,
	// scrambled per-occurrence event lists and let cross-file state pairing
	// (e.g. checkpoint "starting" → "complete") mismatch run-to-run. The
	// window semaphore bounds in-flight files, so memory stays bounded even
	// when a queue fills and its parser blocks.
	queues := make([]chan []parser.LogEntry, len(files))
	for i := range queues {
		queues[i] = make(chan []parser.LogEntry, fileQueueDepth)
	}
	// window bounds how many files are in flight at once. It is a pure
	// throughput/memory knob: the drain below forwards queues in strict index
	// order for ANY window >= 1, so output (Seq stamping, per-occurrence event
	// lists, cross-file state pairing) is identical whatever the value.
	// fanInWindow keeps the small drained+prefetch bound only when every input
	// is self-parallel stderr (each already saturates the CPU and fans out
	// in-flight chunks/queues, so more files at once just inflates RSS); for
	// single-goroutine inputs (compressed CSV/JSON, prefixed compressed stderr,
	// plain sub-threshold files) it returns numWorkers so up to numWorkers
	// files parse concurrently — the pre-window v0.11.0 worker pool.
	window := fanInWindow(files, numWorkers)

	// The window is enforced with per-index START PERMITS, not a shared
	// counting semaphore. Workers claim indices out of order (the cursor
	// hands them out first-come), but the drain consumes queues in strict
	// index order. A shared semaphore acquired by workers yet released by
	// the drain could be held entirely by higher indices while the lowest
	// un-drained index blocks before parsing — the drain then waits forever
	// on that index's queue and the worker waits forever for a slot, a
	// circular wait that hangs the pipeline (silent, no output). Gating each
	// index with its own single-slot permit ties admission to the drain's
	// order: gate[i] is posted exactly once — pre-signalled when i < window,
	// otherwise by the drain the instant it finishes index i-window — so the
	// lowest un-drained index always holds a permit and the cycle cannot form.
	// (With window >= numWorkers every gate a worker can claim is pre-signalled,
	// so that regime is trivially deadlock-free; the small window relies on the
	// per-index ordering above.)
	gate := make([]chan struct{}, len(files))
	for i := range gate {
		gate[i] = make(chan struct{}, 1)
	}
	// Pre-signal the first `window` indices (capped at the file count); the
	// remaining gates are posted by the drain as it advances.
	for i := 0; i < window && i < len(files); i++ {
		gate[i] <- struct{}{}
	}
	var cursor atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(cursor.Add(1)) - 1
				if i >= len(files) {
					return
				}
				<-gate[i] // admission in index order; posted by the drain below
				// The queue must always be closed, even on cancellation,
				// or the ordered drain would block forever on this index.
				if ctx.Err() == nil {
					file := files[i]
					if err := parser.ParseFileTrack(file, queues[i], track); err != nil {
						// Detection failures are already logged; surface
						// parse-stage failures (partial output) as a warning.
						if !isDetectionError(err) {
							slog.Warn("file parsing ended early; output may be partial", "file", file, "err", err)
						}
					} else {
						pb.AddBytes(fileSize(file))
						parsedAny.Store(true)
					}
				}
				close(queues[i])
			}
		}()
	}

	// Ordered fan-in: forward each file's batches in list order. Once a file
	// is fully drained, admit index i+window so exactly `window` files stay in
	// flight (the one now draining plus window-1 ahead), matching the
	// pre-signalled permits above. This is what releases the window.
	for i := range queues {
		out <- []parser.LogEntry{parser.PgBackRestSourceMarker(files[i], false)}
		for batch := range queues[i] {
			out <- batch
		}
		if i+window < len(files) {
			gate[i+window] <- struct{}{}
		}
	}
	wg.Wait()
}

// fileQueueDepth bounds one file's output queue in the multi-file ordered
// fan-in, in batches (256 × 256-entry batches ≈ 64k entries ≈ ~15 MB).
// Deep enough that the drain switches files without a pipeline stall,
// small enough that a parser running ahead of the drain blocks early and
// keeps in-flight memory bounded.
const fileQueueDepth = 256

// smallFanInWindow is the in-flight file count for self-parallel stderr
// inputs: the file the drain is consuming plus one prefetching. Anything
// larger only stacks blocked, already-CPU-saturated pipelines and their
// in-flight chunks/queues (measured: it inflates RSS without moving wall).
const smallFanInWindow = 2

// fanInWindow sizes the ordered fan-in's in-flight window (see
// parseFilesAsync). Determinism is independent of the result — the drain
// forwards queues in strict index order for any window >= 1 — so this only
// trades file-level concurrency against in-flight memory.
//
// The small window is used ONLY when a self-parallel stderr input could be in
// flight — the files parser.UsesStreamParallelStderr flags: large plain stderr
// (parseParallel) and large non-prefixed compressed stderr (parseStreamParallel),
// each of which already saturates the CPU on its own and fans out chunks/queues,
// so admitting many at once multiplies RSS without improving wall time — the
// real memory bound the window exists to hold.
//
// Otherwise every input parses on a single goroutine (compressed CSV/JSON,
// prefixed compressed stderr, plain sub-threshold files, and — crucially —
// compressed stderr sets below the parallel-parse size gate, which now fall back
// to the sequential reader). Those need up to numWorkers files running
// concurrently to keep the pool busy, exactly as the pre-window v0.11.0 worker
// pool did; returning numWorkers removes the file-level throttle (with window >=
// numWorkers every worker's gate is pre-signalled, so the pipeline is trivially
// deadlock-free). Keying off the SAME predicate as the parse router guarantees a
// file that parses sequentially gets the wide window (v0.11.0 throughput, low RSS
// since each file is one goroutine), while a file that self-parallelizes gets the
// small window (RSS bound) — the two decisions can never disagree.
func fanInWindow(files []string, numWorkers int) int {
	for _, f := range files {
		var size int64
		if st, err := os.Stat(f); err == nil {
			size = st.Size()
		}
		if parser.UsesStreamParallelStderr(f, size) {
			return smallFanInWindow
		}
	}
	return numWorkers
}

// buildLogFilters creates a LogFilters struct from command-line flags.
//
// See timeBounds for the time bounds.
func buildLogFilters(beginT, endT time.Time) parser.LogFilters {
	f := timeBounds(beginT, endT)
	f.DbFilter = dbFilter
	f.UserFilter = userFilter
	f.ExcludeUser = excludeUser
	f.AppFilter = appFilter
	return f
}

// timeBounds holds the time window of the zoned logs (PostgreSQL,
// pgBouncer). A naive --begin/--end ("2026-02-04 09:00:00", no zone) is
// projected onto the wall-clock timeline, so it compares against log
// entries in any timezone (see parser.WallClock and PassesFilters).
// --last counts back from now, an instant: it is compared as one, so a log
// written in another zone than the machine's keeps its whole window.
func timeBounds(beginT, endT time.Time) parser.LogFilters {
	if lastFlag != "" {
		return parser.LogFilters{BeginT: beginT, EndT: endT, Instants: true}
	}
	return parser.LogFilters{BeginT: parser.WallClock(beginT), EndT: parser.WallClock(endT)}
}

// exportFormatCount counts how many distinct export formats are requested.
func exportFormatCount() int {
	n := 0
	if jsonFlag || jsonCompactFlag {
		n++
	}
	if yamlFlag {
		n++
	}
	if mdFlag {
		n++
	}
	if htmlFlag {
		n++
	}
	return n
}

// validateFlagCombinations checks flag-combination constraints that depend only
// on the flags, not on the input. Called once before follow mode starts so an
// invalid combo aborts with a non-zero exit rather than being logged and
// retried on every tick.
func validateFlagCombinations() error {
	formatCount := exportFormatCount()
	if jsonFlag && jsonCompactFlag {
		return fmt.Errorf("--json and --json-compact are mutually exclusive")
	}
	if formatCount > 1 && outputFlag != "" {
		return fmt.Errorf("-o/--output is not compatible with multiple export formats (each format writes to its own default file)")
	}
	if formatCount > 1 && (len(sqlDetailFlag) > 0 || len(eventDetailFlag) > 0 || sqlPerformanceFlag || sqlOverviewFlag || pgbackrestDetailFlag != "") {
		return fmt.Errorf("multiple export formats are only supported for the full report (not with --sql-detail, --event-detail, --sql-performance, --sql-overview, --pgbackrest-detail)")
	}
	if patroniDetailFlag && (jsonFlag || jsonCompactFlag || yamlFlag || htmlFlag) {
		return fmt.Errorf("--patroni-detail applies to the text and Markdown reports: --json, --yaml and --html already hold every detail")
	}
	if pgbouncerDetailFlag && (jsonFlag || jsonCompactFlag || yamlFlag || htmlFlag) {
		return fmt.Errorf("--pgbouncer-detail applies to the text and Markdown reports: --json, --yaml and --html already hold every detail")
	}
	if pgbackrestDetailFlag != "" && htmlFlag {
		return fmt.Errorf("--pgbackrest-detail is not supported with --html (the HTML report already holds every stanza's details)")
	}
	if openFlag && !htmlFlag {
		return fmt.Errorf("--open requires --html (nothing to open without an HTML report)")
	}
	if openFlag && formatCount > 1 {
		return fmt.Errorf("--open is not supported with multiple export formats (ambiguous in batch context)")
	}
	if openFlag && followFlag {
		return fmt.Errorf("--open is not supported with --follow (would re-open the browser every cycle)")
	}
	if splitFlag != "" {
		if !htmlFlag {
			return fmt.Errorf("--split requires --html")
		}
		if formatCount > 1 {
			return fmt.Errorf("--split is only supported with --html (not alongside other export formats)")
		}
		if len(sqlDetailFlag) > 0 || len(eventDetailFlag) > 0 || sqlPerformanceFlag || sqlOverviewFlag {
			return fmt.Errorf("--split is only supported for the full HTML report (not with --sql-detail, --event-detail, --sql-performance, --sql-overview)")
		}
	}
	return nil
}

// processAndOutput analyzes filtered logs and outputs results in the requested
// format. workers is the analysis PID-shard count, decided by the caller from
// the expanded file list (see runAnalysisCycle) and threaded into every metrics
// build; inputArgs stays the raw arguments, used only for display (filenames,
// input description, first-file format detection).
func processAndOutput(ctx context.Context, filteredLogs <-chan []parser.LogEntry, startTime time.Time, totalFileSize int64, inputArgs []string, workers int, pb *progressBar, pgbr *analysis.PgBackRestAnalyzer, patroniReport *analysis.PatroniMetrics, pgb []analysis.PgBouncerMetrics) error {
	// Flag-combination constraints are validated once up front (see
	// validateFlagCombinations, called from executeParsing); only the
	// --split short-circuit is left to handle here.
	if splitFlag != "" {
		return runSplitHTML(ctx, filteredLogs, startTime, totalFileSize, inputArgs, pb)
	}

	// Special case: SQL query details (single query analysis)
	if len(sqlDetailFlag) > 0 {
		metrics, processingDuration, err := requireMetrics(ctx, filteredLogs, totalFileSize, startTime, pb, workers)
		if err != nil {
			return err
		}
		w, closer, err := createOutputWriter(outputFlag)
		if err != nil {
			return err
		}
		defer closer()

		if jsonFlag {
			output.ExportSQLDetailJSON(w, metrics, sqlDetailFlag)
		} else if yamlFlag {
			output.ExportSQLDetailYAML(w, metrics, sqlDetailFlag)
		} else if mdFlag {
			output.ExportSQLDetailMarkdown(w, metrics, sqlDetailFlag)
		} else {
			PrintProcessingSummary(metrics.Global.Count, processingDuration, totalFileSize)
			output.PrintSQLDetails(metrics, sqlDetailFlag)
		}
		return closer()
	}

	// Special case: the detailed pgBackRest report
	if pgbackrestDetailFlag != "" {
		return renderPgBackRestDetail(ctx, filteredLogs, startTime, totalFileSize, workers, pb, pgbr)
	}

	// Special case: the detailed Patroni report
	if patroniDetailFlag {
		return renderPatroniDetail(ctx, filteredLogs, startTime, totalFileSize, workers, pb, pgbr, patroniReport)
	}

	// Special case: event pattern details (lookup by ID like wa-aBc1),
	// pgBackRest's errors and warnings included
	if len(eventDetailFlag) > 0 {
		metrics := analysis.AggregateMetricsObserved(ctx, filteredLogs, workers, pgbr)
		pb.Finish()
		if ctx.Err() != nil {
			return errInterrupted
		}
		processingDuration := time.Since(startTime)
		var pbr []analysis.PgBackRestMetrics
		if pgbr != nil && pgBackRestInScope() {
			pbr = pgbr.Finalize()
		}
		metrics.Patroni = patroniReport
		metrics.PgBouncer = pgb
		if metrics.Global.Count == 0 && len(pbr) == 0 && patroniReport == nil && len(pgb) == 0 {
			return errNoEntries
		}
		return writeEventDetails(metrics, pbr, reportEntries(metrics, pgb, pbr), processingDuration, totalFileSize)
	}

	// Special case: SQL performance (detailed aggregated query statistics)
	// Skip if --full is set (will be included in full report)
	if sqlPerformanceFlag && !fullFlag {
		metrics, processingDuration, err := requireMetrics(ctx, filteredLogs, totalFileSize, startTime, pb, workers)
		if err != nil {
			return err
		}
		w, closer, err := createOutputWriter(outputFlag)
		if err != nil {
			return err
		}
		defer closer()

		if jsonFlag {
			output.ExportSQLPerformanceJSON(w, metrics.SQL)
		} else if yamlFlag {
			output.ExportSQLPerformanceYAML(w, metrics.SQL)
		} else if mdFlag {
			output.ExportSQLSummaryMarkdown(w, metrics.SQL, metrics.TempFiles, metrics.Locks)
		} else {
			PrintProcessingSummary(metrics.Global.Count, processingDuration, totalFileSize)
			output.PrintSQLSummaryWithContext(metrics.SQL, metrics.TempFiles, metrics.Locks, false)
		}
		return closer()
	}

	// Special case: SQL overview (query type statistics with dimensional breakdown)
	// Skip if --full is set (will be included in full report)
	if sqlOverviewFlag && !fullFlag {
		metrics, processingDuration, err := requireMetrics(ctx, filteredLogs, totalFileSize, startTime, pb, workers)
		if err != nil {
			return err
		}
		w, closer, err := createOutputWriter(outputFlag)
		if err != nil {
			return err
		}
		defer closer()

		if jsonFlag {
			output.ExportSQLOverviewJSON(w, metrics.SQL)
		} else if yamlFlag {
			output.ExportSQLOverviewYAML(w, metrics.SQL)
		} else if mdFlag {
			output.ExportSQLOverviewMarkdown(w, metrics.SQL)
		} else {
			PrintProcessingSummary(metrics.Global.Count, processingDuration, totalFileSize)
			output.PrintSQLOverview(metrics.SQL)
		}
		return closer()
	}

	// Default: full analysis with all metrics
	metrics := analysis.AggregateMetricsObserved(ctx, filteredLogs, workers, pgbr)
	// Aggregation drained the input — parse is done. Clear the bar
	// before any subsequent stderr/stdout write (PrintProcessingSummary
	// and the section renderers below). The defer in runAnalysisCycle
	// would otherwise fire too late, leaving the bar stuck next to the
	// summary line.
	pb.Finish()
	if ctx.Err() != nil {
		return errInterrupted
	}
	processingDuration := time.Since(startTime)

	// The pipeline is drained: the observer has seen every entry.
	var pbr []analysis.PgBackRestMetrics
	if pgbr != nil {
		pbr = pgbr.Finalize()
	}

	// Check if any log entries were successfully parsed. A run with no
	// PostgreSQL entry still prints its pgBackRest report, or its Patroni
	// one, or its pgBouncer one: a pooler report that did parse is not the
	// PostgreSQL track's to lose, and a filter that matches no backend --
	// or an input the detector rejected -- must not turn a complete
	// pgBouncer report into an empty run.
	inScope := pgBackRestInScope()
	if metrics.Global.Count == 0 && patroniReport == nil {
		switch {
		case len(pgb) > 0:
			if !inScope {
				pbr = nil
			}
			return renderReport(analysis.AggregatedMetrics{}, pbr, pgb, true, nil, inputArgs, totalFileSize, processingDuration)
		case len(pbr) == 0:
			return errNoEntries
		case !inScope:
			return errPgBackRestOutOfScope
		}
		return renderPgBackRestOnlyReport(pbr, inputArgs, totalFileSize, processingDuration)
	}
	if !inScope {
		pbr = nil
	}

	// Validate that we have a valid time range
	// Note: MaxTimestamp can be equal to MinTimestamp if there's only one log entry
	if metrics.Global.Count > 0 && (metrics.Global.MaxTimestamp.IsZero() || metrics.Global.MaxTimestamp.Before(metrics.Global.MinTimestamp)) {
		return fmt.Errorf("invalid time range: MinTimestamp=%v, MaxTimestamp=%v",
			metrics.Global.MinTimestamp, metrics.Global.MaxTimestamp)
	}

	return renderReport(metrics, pbr, pgb, false, patroniReport, inputArgs, totalFileSize, processingDuration)
}

// renderReport writes the full report in the requested format(s). It is the
// single output dispatcher: the PostgreSQL report with its pgBackRest,
// Patroni and pgBouncer sections, and the pure pgBouncer report, all go
// through it, so -o, multi-format export, --open and the "Report saved to"
// notice behave identically everywhere. pgbOnly marks a pure pgBouncer
// run: metrics is then the zero value and the renderers emit the pooler
// report alone.
func renderReport(metrics analysis.AggregatedMetrics, pbr []analysis.PgBackRestMetrics, pgb []analysis.PgBouncerMetrics, pgbOnly bool, patroniReport *analysis.PatroniMetrics, inputArgs []string, totalFileSize int64, processingDuration time.Duration) error {
	// Determine which sections to display
	// --full forces all sections and ignores individual section flags
	var sections []string
	if fullFlag {
		sections = []string{"all"}
	} else {
		sections = buildSectionList()
	}

	// Beside a PostgreSQL report, the pooler section is part of the full
	// report only, as the pgBackRest and Patroni ones are: a section option
	// leaves it out of text, Markdown, JSON and YAML. HTML, which shows
	// every PostgreSQL section whatever the options, keeps it, as it keeps
	// Patroni's; so does a pooler-only run. Its entries stay in the header
	// count either way, as Patroni's do.
	pgbShown := pgb
	if !pgbOnly && !(len(sections) == 1 && sections[0] == "all") {
		pgbShown = nil
	}

	// Patroni is a section of the full report, and the whole report when no
	// PostgreSQL log was given, whatever the section flags.
	if patroniReport != nil {
		patroniReport.CorrelatePostgres(metrics.Server.Timeline)
		metrics.Patroni = patroniReport
		if metrics.Global.Count == 0 {
			sections = append(sections, "patroni")
		}
	}

	// A PGBACKREST section and a pgBouncer one follow the PostgreSQL report
	// in every format when there are any (for --html, the web app's own
	// sections).
	rw := reportWriters{
		json: func(w io.Writer) {
			output.ExportJSONCombined(w, metrics, pbr, pgbShown, sections, fullFlag, jsonCompactFlag, pgbOnly)
		},
		yaml: func(w io.Writer) { output.ExportYAMLCombined(w, metrics, pbr, pgbShown, sections, fullFlag, pgbOnly) },
		markdown: func(w io.Writer) {
			output.ExportMarkdownCombined(w, metrics, pgbShown, sections, fullFlag, pgbOnly)
			output.ExportPgBackRestMarkdown(w, pbr, fullFlag)
		},
		html: func(w io.Writer, info output.HTMLReportInfo) error {
			return output.ExportHTMLCombined(w, metrics, pbr, pgb, info, sections, false, pgbOnly)
		},
		text: func() {
			// The header counts the PostgreSQL entries and the pooler
			// records alike.
			entries := metrics.Global.Count + patroniEntries(metrics) + poolerEntries(pgb)
			PrintProcessingSummary(entries, processingDuration, totalFileSize)
			output.PrintMetricsCombined(metrics, pgbShown, sections, fullFlag, pgbOnly)
			output.PrintPgBackRestReport(pbr, fullFlag)
		},
	}

	// Multi-format export: render each selected format to its default file
	if exportFormatCount() > 1 {
		return renderMultipleFormats(rw, inputArgs, totalFileSize, processingDuration)
	}
	return dispatchFormattedOutput(rw, inputArgs, totalFileSize, processingDuration)
}

// writeEventDetails writes --event-detail's patterns, PostgreSQL's events
// and the pgBackRest, Patroni and pgBouncer warnings and errors alike.
func writeEventDetails(metrics analysis.AggregatedMetrics, pbr []analysis.PgBackRestMetrics, entries int, processingDuration time.Duration, totalFileSize int64) error {
	w, closer, err := createOutputWriter(outputFlag)
	if err != nil {
		return err
	}
	defer closer()

	if jsonFlag {
		output.ExportEventDetailJSON(w, metrics, pbr, eventDetailFlag)
	} else if yamlFlag {
		output.ExportEventDetailYAML(w, metrics, pbr, eventDetailFlag)
	} else if mdFlag {
		output.ExportEventDetailMarkdown(w, metrics, pbr, eventDetailFlag)
	} else {
		PrintProcessingSummary(entries, processingDuration, totalFileSize)
		output.PrintEventDetails(metrics, pbr, eventDetailFlag)
	}
	return closer()
}

// reportWriters renders one report in each output format.
type reportWriters struct {
	json, yaml, markdown func(io.Writer)
	html                 func(io.Writer, output.HTMLReportInfo) error
	text                 func()
}

// dispatchFormattedOutput picks an output format from the --json/--yaml/
// --md/--html flags (falling back to the default text report) and
// renders through the matching writer. Shared by the full report and the
// pgBackRest-only report (renderPgBackRestOnlyReport).
func dispatchFormattedOutput(rw reportWriters, inputArgs []string, totalFileSize int64, processingDuration time.Duration) error {
	if jsonFlag || jsonCompactFlag {
		return writeSimpleReport(outputFlag, rw.json)
	}
	if yamlFlag {
		return writeSimpleReport(outputFlag, rw.yaml)
	}
	if mdFlag {
		return writeSimpleReport(outputFlag, rw.markdown)
	}
	if htmlFlag {
		return writeHTMLReport(inputArgs, totalFileSize, processingDuration, rw.html)
	}
	rw.text()
	return nil
}

// writeSimpleReport opens the --output writer (or stdout), lets write
// render into it, and closes it — the shared skeleton behind
// --json/--yaml/--md.
func writeSimpleReport(path string, write func(io.Writer)) error {
	w, closer, err := createOutputWriter(path)
	if err != nil {
		return err
	}
	defer closer()
	write(w)
	return closer()
}

// writeHTMLReport opens the HTML output file (named from --output or
// derived from the input), builds the shared HTMLReportInfo, lets write
// render the report, then announces and optionally opens the saved
// file — the shared skeleton behind --html.
func writeHTMLReport(inputArgs []string, totalFileSize int64, processingDuration time.Duration, write func(io.Writer, output.HTMLReportInfo) error) error {
	outputName := outputFlag
	if outputName == "" {
		outputName = generateHTMLFilename(inputArgs)
	}

	w, closer, err := createOutputWriter(outputName)
	if err != nil {
		return err
	}
	defer closer()

	detectedFormat := reportFormat(inputArgs)

	reportInfo := output.HTMLReportInfo{
		Filename:    generateInputDescription(inputArgs),
		FileSize:    totalFileSize,
		ProcessTime: float64(processingDuration.Milliseconds()),
		Format:      detectedFormat,
		Version:     version,

		RefreshSeconds: followRefreshSeconds(),
	}

	if err := write(w, reportInfo); err != nil {
		return fmt.Errorf("failed to write HTML report: %w", err)
	}

	// Flush and close before announcing or opening the file so the
	// browser never reads a truncated report (and disk-full errors
	// surface instead of a silent partial write).
	if err := closer(); err != nil {
		return err
	}

	// In follow mode, be less verbose about saved files
	if !followFlag {
		fmt.Printf("Report saved to %s\n", outputName)
	}
	if openFlag {
		openInBrowser(outputName)
	}
	return nil
}

// runSplitHTML consumes the stream, aggregates it into per-interval periods and
// writes a single HTML report with a period selector. Used for --split --html.
func runSplitHTML(ctx context.Context, filteredLogs <-chan []parser.LogEntry, startTime time.Time, totalFileSize int64, inputArgs []string, pb *progressBar) error {
	interval, err := parseDuration(splitFlag)
	if err != nil || interval <= 0 {
		return fmt.Errorf("invalid --split interval %q (use e.g. 1d, 3h, 5m): %v", splitFlag, err)
	}

	buckets, err := analysis.AggregateMetricsBySplit(ctx, filteredLogs, interval)
	pb.Finish()
	if ctx.Err() != nil {
		return errInterrupted
	}
	if err != nil {
		return err
	}
	if len(buckets) == 0 && (splitState == nil || len(splitState.closed) == 0) {
		return fmt.Errorf("no timestamped log entries to split into periods")
	}
	processingDuration := time.Since(startTime)

	outputName := outputFlag
	if outputName == "" {
		outputName = generateHTMLFilename(inputArgs)
	}
	w, closer, err := createOutputWriter(outputName)
	if err != nil {
		return err
	}
	defer closer()

	detectedFormat := reportFormat(inputArgs)
	reportInfo := output.HTMLReportInfo{
		Filename:    generateInputDescription(inputArgs),
		FileSize:    totalFileSize,
		ProcessTime: float64(processingDuration.Milliseconds()),
		Format:      detectedFormat,
		Version:     version,

		RefreshSeconds: followRefreshSeconds(),
	}
	periods, err := output.CompressSplitPeriods(buckets, reportInfo, buildSectionList())
	if err != nil {
		return fmt.Errorf("failed to write split HTML report: %w", err)
	}
	if splitState != nil {
		periods = splitState.periods(buckets, periods)
	}
	if err := output.ExportHTMLSplitPeriods(w, periods, reportInfo); err != nil {
		return fmt.Errorf("failed to write split HTML report: %w", err)
	}
	if err := closer(); err != nil {
		return err
	}
	if !followFlag {
		fmt.Printf("Report saved to %s (%d periods)\n", outputName, len(periods))
	}
	if openFlag {
		openInBrowser(outputName)
	}
	return nil
}

// generateInputDescription creates a human-readable description of input files.
// For a single file, returns its basename. For multiple files, returns "N files".
func generateInputDescription(args []string) string {
	if len(args) == 1 {
		return filepath.Base(args[0])
	}
	return fmt.Sprintf("%d files", len(args))
}

// generateHTMLFilename creates an output filename based on input arguments.
// If a single file is given, uses its basename with .html extension.
// Otherwise uses "quellog_report.html".
func generateHTMLFilename(args []string) string {
	if len(args) == 1 {
		// Single file: use its basename
		base := filepath.Base(args[0])
		// Remove extension(s) like .log, .csv, .log.gz, etc.
		for {
			ext := filepath.Ext(base)
			if ext == "" || (ext != ".log" && ext != ".csv" && ext != ".gz" && ext != ".zst" && ext != ".tar" && ext != ".tgz") {
				break
			}
			base = strings.TrimSuffix(base, ext)
		}
		if base == "" {
			base = "quellog_report"
		}
		return base + ".html"
	}
	return "quellog_report.html"
}

// defaultExportName builds the default output filename for multi-format export.
// Single input  -> "quellog-<stem>.<ext>" (stem strips the last extension only).
// Multi / stdin -> "quellog.<ext>".
func defaultExportName(ext string, inputArgs []string) string {
	if len(inputArgs) != 1 || inputArgs[0] == "-" {
		return "quellog." + ext
	}
	base := filepath.Base(inputArgs[0])
	if dot := strings.LastIndex(base, "."); dot > 0 {
		base = base[:dot]
	}
	if base == "" {
		return "quellog." + ext
	}
	return "quellog-" + base + "." + ext
}

// renderMultipleFormats writes the full report to one file per selected format,
// using default filenames. Called only when 2+ format flags are set.
func renderMultipleFormats(rw reportWriters, inputArgs []string, totalFileSize int64, processingDuration time.Duration) error {
	write := func(ext string, render func(io.Writer) error) error {
		name := defaultExportName(ext, inputArgs)
		w, closer, err := createOutputWriter(name)
		if err != nil {
			return err
		}
		defer closer()
		if err := render(w); err != nil {
			return fmt.Errorf("failed to write %s report: %w", ext, err)
		}
		if err := closer(); err != nil {
			return err
		}
		if !followFlag {
			fmt.Printf("Report saved to %s\n", name)
		}
		return nil
	}
	simple := func(render func(io.Writer)) func(io.Writer) error {
		return func(w io.Writer) error { render(w); return nil }
	}

	if jsonFlag || jsonCompactFlag {
		if err := write("json", simple(rw.json)); err != nil {
			return err
		}
	}
	if yamlFlag {
		if err := write("yaml", simple(rw.yaml)); err != nil {
			return err
		}
	}
	if mdFlag {
		if err := write("md", simple(rw.markdown)); err != nil {
			return err
		}
	}
	if htmlFlag {
		detectedFormat := reportFormat(inputArgs)
		reportInfo := output.HTMLReportInfo{
			Filename:    generateInputDescription(inputArgs),
			FileSize:    totalFileSize,
			ProcessTime: float64(processingDuration.Milliseconds()),
			Format:      detectedFormat,
			Version:     version,

			RefreshSeconds: followRefreshSeconds(),
		}
		if err := write("html", func(w io.Writer) error {
			return rw.html(w, reportInfo)
		}); err != nil {
			return err
		}
	}
	return nil
}

// buildSectionList returns the list of sections to display based on flags.
// If no section flags are set, returns ["all"] to display everything.
func buildSectionList() []string {
	sections := []string{}

	if summaryFlag {
		sections = append(sections, "summary")
	}
	if checkpointsFlag {
		sections = append(sections, "checkpoints")
	}
	if eventsFlag {
		sections = append(sections, "events")
	}
	if errorsFlag {
		sections = append(sections, "errors")
	}
	if sqlSummaryFlag {
		sections = append(sections, "sql_summary")
	}
	if tempfilesFlag {
		sections = append(sections, "tempfiles")
	}
	if locksFlag {
		sections = append(sections, "locks")
	}
	if maintenanceFlag {
		sections = append(sections, "maintenance")
	}
	if connectionsFlag {
		sections = append(sections, "connections")
	}
	if clientsFlag {
		sections = append(sections, "clients")
	}
	if serverFlag {
		sections = append(sections, "server")
	}

	// If no specific sections selected, show all
	if len(sections) == 0 {
		sections = []string{"all"}
	}

	return sections
}

// validateTimeFilters checks that time filter flags are compatible.
func validateTimeFilters() error {
	if beginTime != "" && endTime != "" && windowFlag != "" {
		return fmt.Errorf("--begin, --end, and --window cannot all be used together")
	}

	// --last cannot be used with other time filters
	if lastFlag != "" {
		if beginTime != "" || endTime != "" || windowFlag != "" {
			return fmt.Errorf("--last cannot be used with --begin, --end, or --window")
		}
	}
	return nil
}

// applyTimeWindow applies the time window to the begin/end times.
// If window is specified and only one of begin/end is set, it calculates the other.
func applyTimeWindow(begin, end time.Time, window time.Duration) (time.Time, time.Time) {
	if window <= 0 {
		return begin, end
	}

	// If both begin and end are set, window is ignored
	if !begin.IsZero() && !end.IsZero() {
		return begin, end
	}

	// Calculate missing boundary
	if !begin.IsZero() && end.IsZero() {
		end = begin.Add(window)
	} else if begin.IsZero() && !end.IsZero() {
		begin = end.Add(-window)
	} else {
		// Neither begin nor end is set
		slog.Warn("--window specified but neither --begin nor --end is set; ignoring --window")
	}

	return begin, end
}

// calculateTotalFileSize computes the total size of all input files.
func calculateTotalFileSize(files []string) int64 {
	var total int64
	for _, file := range files {
		if fi, err := os.Stat(file); err == nil {
			total += fi.Size()
		}
	}
	return total
}

// reportEntries is the count the header line gives: the PostgreSQL entries
// and the Patroni and pooler records alike, as the full report counts them,
// or the pgBackRest lines read when there is nothing else.
func reportEntries(m analysis.AggregatedMetrics, pgb []analysis.PgBouncerMetrics, pbr []analysis.PgBackRestMetrics) int {
	if n := m.Global.Count + patroniEntries(m) + poolerEntries(pgb); n > 0 {
		return n
	}
	return analysis.PgBackRestLinesRead(pbr)
}

// followRefreshSeconds is the reload interval of an HTML report written by
// --follow: the cycle interval, at least a second. 0 outside --follow.
func followRefreshSeconds() int {
	if !followFlag {
		return 0
	}
	return max(1, int(intervalFlag.Round(time.Second)/time.Second))
}

// PrintProcessingSummary displays a summary line showing processing statistics.
// The build version is prefixed so pasted output is self-identifying ("dev" for
// local builds, the real tag for goreleaser builds).
func PrintProcessingSummary(numEntries int, duration time.Duration, fileSize int64) {
	fmt.Printf("quellog %s – %d entries processed in %.2f s (%s)\n",
		version, numEntries, duration.Seconds(), output.FormatBytes(fileSize))
}

// createOutputWriter returns an io.Writer for the given output path and a
// closer that MUST be checked on the success path.
//
// If path is empty, it returns os.Stdout with a no-op closer. Otherwise it
// creates the file and wraps it in a bufio.Writer: the interposed buffer is
// what makes error reporting reliable. The exporters wrap w in their own
// buffered writer and swallow its Flush error; by writing into our bufio,
// that swallowed flush becomes an in-memory copy that cannot fail, and the
// real I/O happens at our checked Flush (catching disk-full / quota) and
// Close (catching deferred errors on networked filesystems). Without this,
// a report written to a full disk would silently truncate and quellog
// would still exit 0.
//
// A regular file is written to a temporary file of the same directory that
// the closer renames over path (over a symbolic link's target): a reader (a
// web server serving the report, the next --follow cycle) never sees it
// empty or half written, and a run stopped while writing leaves the
// previous report whole. A device or a pipe (/dev/stdout, a FIFO), a report
// in a directory where no file can be created, and one whose owner or group
// cannot be given to its replacement, are written in place as before. The closer acts once; callers that defer it and also call it
// get nil the second time.
func createOutputWriter(path string) (io.Writer, func() error, error) {
	if path == "" {
		return os.Stdout, func() error { return nil }, nil
	}
	inPlace := func() (io.Writer, func() error, error) {
		f, err := os.Create(path)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create output file %q: %w", path, err)
		}
		return bufferedCloser(f, path, nil)
	}
	// A symbolic link keeps pointing at the report: write next to its target.
	target := path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		target = real
	} else if li, lerr := os.Lstat(path); lerr == nil && li.Mode()&os.ModeSymlink != 0 {
		// A link to a report that does not exist yet: there is nothing to
		// replace, create it through the link.
		return inPlace()
	}
	fi, statErr := os.Stat(target)
	if statErr == nil && !fi.Mode().IsRegular() {
		return inPlace()
	}
	f, err := createTempBeside(target)
	if err != nil {
		if statErr == nil {
			// A report the directory does not let us replace, but that we
			// may still overwrite: write it in place, as before.
			return inPlace()
		}
		return nil, nil, fmt.Errorf("failed to create output file %q: %w", path, err)
	}
	if statErr == nil {
		// Keep the replaced report's owner, group and permissions, as
		// os.Create would. An owner the system does not let us give is
		// kept by writing in place.
		if !keepOwner(f, fi) {
			f.Close()
			os.Remove(f.Name())
			return inPlace()
		}
		f.Chmod(fi.Mode().Perm())
	}
	return bufferedCloser(f, path, func() error { return os.Rename(f.Name(), target) })
}

// bufferedCloser wraps f in a bufio.Writer and returns the closer of
// createOutputWriter: flush, sync and close f, then publish it (rename a
// temporary file over path) when publish is set. On failure a temporary
// file is removed.
func bufferedCloser(f *os.File, path string, publish func() error) (io.Writer, func() error, error) {
	bw := bufio.NewWriter(f)
	done := false
	return bw, func() error {
		if done {
			return nil
		}
		done = true
		fail := func(what string, err error) error {
			if publish != nil {
				os.Remove(f.Name())
			}
			return fmt.Errorf("failed to %s output file %q: %w", what, path, err)
		}
		if err := bw.Flush(); err != nil {
			f.Close()
			return fail("write", err)
		}
		if publish != nil {
			if err := f.Sync(); err != nil {
				f.Close()
				return fail("write", err)
			}
		}
		if err := f.Close(); err != nil {
			return fail("close", err)
		}
		if publish != nil {
			if err := publish(); err != nil {
				return fail("write", err)
			}
		}
		return nil
	}, nil
}

// createTempBeside creates a new file next to path under a name no other
// file has, with the mode os.Create would give it (0666 less the umask):
// a web server running under another account keeps reading the report.
func createTempBeside(path string) (*os.File, error) {
	dir, base := filepath.Split(path)
	for i := 0; ; i++ {
		name := filepath.Join(dir, "."+base+".tmp-"+strconv.Itoa(os.Getpid())+"-"+strconv.Itoa(i))
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if err == nil || !errors.Is(err, os.ErrExist) || i == 99 {
			return f, err
		}
	}
}

// shardWorkers picks the analysis PID-shard count for an input set. It
// returns > 1 only for large, uncompressed plain-stderr inputs where
// LogEntry.PID is the PostgreSQL backend PID (the data-parallel fan-out's
// precondition); everything else stays single-shard (always correct).
//
// QUELLOG_SHARD_WORKERS overrides the count for benchmarking — it bypasses
// the format/size gate, so only point it at plain stderr.
func shardWorkers(inputArgs []string) int {
	if v := os.Getenv("QUELLOG_SHARD_WORKERS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			return n
		}
	}
	if len(inputArgs) == 0 {
		return 1
	}
	// Sharding pays off above ~256 MB of DECOMPRESSED content, since analysis
	// work scales with decompressed size — not the on-disk size. Compressed
	// inputs are scaled up by a conservative log-expansion factor first, so a
	// 245 MB .gz (≈ 4.5 GB decompressed) shards while a small one does not.
	const minSize = 256 << 20
	if estimatedDecompressedSize(inputArgs) < minSize {
		return 1
	}
	for _, f := range inputArgs {
		if !parser.SupportsPIDSharding(f) {
			return 1
		}
	}
	n := runtime.NumCPU() - 2
	if n < 2 {
		n = 2
	}
	if n > 8 {
		n = 8
	}
	return n
}

// logExpansionFactor is a conservative estimate of how much a compressed
// PostgreSQL log expands when decompressed. Measured ratios are ~14-18x (gzip
// 18x, zstd 14x on a 4.5 GB log); 8 is a deliberate floor so we never
// over-estimate — at worst a poorly-compressing input shards slightly below
// the 256 MB target, which only costs the bounded fan-out setup.
const logExpansionFactor = 8

// estimatedDecompressedSize sums the byte volume the analysis stage will
// process: compressed inputs scaled up by logExpansionFactor, plain inputs
// (including uncompressed tar) counted at their on-disk size.
func estimatedDecompressedSize(inputArgs []string) int64 {
	var total int64
	for _, f := range inputArgs {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		sz := fi.Size()
		if isCompressedInput(f) {
			sz *= logExpansionFactor
		}
		total += sz
	}
	return total
}

// isCompressedInput reports whether a file is gzip/zstd-compressed (including
// compressed tar) and therefore expands when decompressed. A plain .tar is a
// 1:1 container and is not counted as compressed.
func isCompressedInput(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".gz", ".zst", ".zstd", ".tgz", ".tzst"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// errNoEntries is returned when nothing is left to analyze once parsing and
// filtering are done. A quiet time window ends here as well as an unreadable
// file, so the message points at both.
var errNoEntries = errors.New("no log entries to analyze: check that the files are readable and in a supported format, and that the filters match some entries")

// errInterrupted is returned in place of a report when a signal stopped the
// run while it read the logs: the report would hold only part of them, and
// replace a whole one.
var errInterrupted = errors.New("interrupted while reading the logs: no report written")

// errPgBackRestOutOfScope replaces errNoEntries when pgBackRest lines were
// read but the options leave the pgBackRest report out.
var errPgBackRestOutOfScope = errors.New("no PostgreSQL log entries to analyze (check that the filters match some entries); the pgBackRest lines read are reported only without --dbname, --dbuser, --exclude-user, --appname or a section option")

// requireMetrics aggregates metrics and returns an error if no log entries
// were parsed.
func requireMetrics(ctx context.Context, filteredLogs <-chan []parser.LogEntry, totalFileSize int64, startTime time.Time, pb *progressBar, workers int) (analysis.AggregatedMetrics, time.Duration, error) {
	metrics := analysis.AggregateMetricsWithWorkers(ctx, filteredLogs, workers)
	// Aggregation has drained the input channel — parsing is fully
	// done. Clear the progress bar before any subsequent stderr write
	// (PrintProcessingSummary, slog warnings, …) so the redrawn line
	// doesn't clobber them.
	pb.Finish()
	if ctx.Err() != nil {
		return analysis.AggregatedMetrics{}, 0, errInterrupted
	}
	processingDuration := time.Since(startTime)
	if metrics.Global.Count == 0 {
		return analysis.AggregatedMetrics{}, 0, errNoEntries
	}
	return metrics, processingDuration, nil
}
