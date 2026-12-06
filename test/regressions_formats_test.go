package quellog_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Format-targeted regression tests for the syslog variants and the
// stdin path. The stderr/UTC and stderr/CET formats are exercised by
// every other fixture in the corpus.

// TestRegression_SyslogBSDFormat verifies the BSD syslog format
// (`Apr 20 08:00:00 dbhost01 postgres[30001]: ...`) parses correctly,
// timestamps are recognized and continuation lines fold.
func TestRegression_SyslogBSDFormat(t *testing.T) {
	got := runFixtureJSON(t, "testdata/regressions/parsers/syslog_bsd.log")
	summary := got["summary"].(map[string]any)
	if total, _ := summary["total_logs"].(float64); total != 7 {
		t.Errorf("summary.total_logs = %v, want 7 (8 raw lines, ERROR+STATEMENT folds into 1)", total)
	}
	events, _ := got["events"].([]any)
	counts := map[string]int{}
	for _, e := range events {
		m := e.(map[string]any)
		counts[m["type"].(string)] = int(m["count"].(float64))
	}
	if counts["LOG"] != 6 {
		t.Errorf("events.LOG.count = %d, want 6", counts["LOG"])
	}
	if counts["ERROR"] != 1 {
		t.Errorf("events.ERROR.count = %d, want 1", counts["ERROR"])
	}
	// Checkpoint metrics should be extracted from the BSD-formatted lines.
	if _, ok := got["checkpoints"]; !ok {
		t.Error("expected 'checkpoints' section, missing (BSD format checkpoint not parsed?)")
	}
}

// TestRegression_SyslogRFC5424Format verifies the RFC 5424 format
// (`<134>1 2026-04-20T09:00:00.100+00:00 host postgres 31001 - - ...`)
// parses correctly and that the priority field doesn't leak into the
// message text.
func TestRegression_SyslogRFC5424Format(t *testing.T) {
	got := runFixtureJSON(t, "testdata/regressions/parsers/syslog_rfc5424.log")
	summary := got["summary"].(map[string]any)
	if total, _ := summary["total_logs"].(float64); total != 5 {
		t.Errorf("summary.total_logs = %v, want 5 (6 lines, ERROR+STATEMENT folds)", total)
	}
	events, _ := got["events"].([]any)
	counts := map[string]int{}
	for _, e := range events {
		m := e.(map[string]any)
		counts[m["type"].(string)] = int(m["count"].(float64))
	}
	if counts["ERROR"] != 1 {
		t.Errorf("events.ERROR.count = %d, want 1", counts["ERROR"])
	}
	// The priority prefix '<134>1' must be stripped from the message —
	// it should not appear in any top_events signature.
	topEvents, _ := got["top_events"].([]any)
	for _, e := range topEvents {
		m := e.(map[string]any)
		if msg, _ := m["message"].(string); strings.Contains(msg, "<134>") {
			t.Errorf("priority prefix leaked into top_events.message: %q", msg)
		}
	}
}

// TestRegression_StdinInput verifies that piping a log through stdin
// works end to end: format autodetect, parsing, and a coherent JSON
// output.
func TestRegression_StdinInput(t *testing.T) {
	if harnessBinary == "" {
		t.Fatal("harness binary not built")
	}
	fixture, err := os.ReadFile("testdata/regressions/locks/deadlock_basic.log")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	cmd := exec.Command(harnessBinary, "-", "--json")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := io.Copy(stdin, bytes.NewReader(fixture)); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait: %v\nstderr: %s", err, stderr.String())
	}

	var doc map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("parse JSON: %v\nstdout: %s", err, stdout.String())
	}

	// Sanity: same content as running on the file directly.
	summary := doc["summary"].(map[string]any)
	if total, _ := summary["total_logs"].(float64); total < 2 {
		t.Errorf("stdin input produced %v logs, expected at least 2", total)
	}
	if locks, ok := doc["locks"].(map[string]any); ok {
		if dl, _ := locks["deadlock_events"].(float64); dl != 1 {
			t.Errorf("locks.deadlock_events = %v via stdin, want 1", dl)
		}
	} else {
		t.Error("missing 'locks' section in stdin output")
	}
}

// TestRegression_SyslogWhateverThePackaging pins that a syslog log gives
// the same report compressed or on stdin as plain. Those paths read a
// stream, and used to skip the per-PID syslog reader: the [N-k]
// continuation lines were left as entries of their own, and the queries
// whose text starts on one were lost (1385 → 181 on syslog_rfc5424.log).
func TestRegression_SyslogWhateverThePackaging(t *testing.T) {
	for _, name := range []string{"syslog.log", "syslog_bsd.log", "syslog_rfc5424.log"} {
		t.Run(name, func(t *testing.T) {
			plain := "testdata/" + name
			data := mustRead(t, plain)
			want := jsonOf(runJSON(t, plain))
			dir := t.TempDir()
			gz := filepath.Join(dir, name+".gz")
			zst := filepath.Join(dir, name+".zst")
			if err := os.WriteFile(gz, gzipBytes(t, data), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(zst, zstdBytes(t, data), 0o644); err != nil {
				t.Fatal(err)
			}
			variants := map[string]map[string]any{
				"gzip":  runJSON(t, gz),
				"zstd":  runJSON(t, zst),
				"stdin": runJSONWithStdin(t, data),
			}
			for variant, doc := range variants {
				if got := jsonOf(doc); got != want {
					t.Errorf("%s report differs from the plain file's", variant)
				}
			}
		})
	}
}

// syslogQueries maps each query ID of doc's SQL report to its count.
func syslogQueries(doc map[string]any) map[string]float64 {
	counts := map[string]float64{}
	sp, _ := doc["sql_performance"].(map[string]any)
	queries, _ := sp["queries"].([]any)
	for _, q := range queries {
		m := q.(map[string]any)
		counts[m["id"].(string)] = m["count"].(float64)
	}
	return counts
}

// TestRegression_SyslogRealCaptures runs the real syslog captures of
// testdata/syslog_real/ (stock Debian and Rocky servers, rsyslog and
// syslog-ng). Each gives the same report plain, compressed and on stdin,
// and the queries of the stderr log written during the same run, with
// their IDs: rsyslog's #011 tab escape must not reach the query text. In
// debian-rsyslog journald dropped a few messages on their way to rsyslog,
// so its syslog queries need only be found in the stderr log.
func TestRegression_SyslogRealCaptures(t *testing.T) {
	captures := []struct {
		name     string
		complete bool
	}{
		{"debian-rsyslog", false},
		{"debian-syslogng", true},
		{"rocky-rsyslog", true},
	}
	for _, c := range captures {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join("testdata/syslog_real", c.name)
			plain := filepath.Join(dir, "syslog.log")
			data := mustRead(t, plain)
			doc := runJSON(t, plain)
			want := jsonOf(doc)

			tmp := t.TempDir()
			gz := filepath.Join(tmp, "syslog.log.gz")
			zst := filepath.Join(tmp, "syslog.log.zst")
			if err := os.WriteFile(gz, gzipBytes(t, data), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(zst, zstdBytes(t, data), 0o644); err != nil {
				t.Fatal(err)
			}
			variants := map[string]map[string]any{
				"gzip":  runJSON(t, gz),
				"zstd":  runJSON(t, zst),
				"stdin": runJSONWithStdin(t, data),
			}
			for variant, vdoc := range variants {
				if got := jsonOf(vdoc); got != want {
					t.Errorf("%s report differs from the plain file's", variant)
				}
			}

			got := syslogQueries(doc)
			ref := syslogQueries(runJSON(t, filepath.Join(dir, "stderr.log")))
			for id, n := range got {
				if ref[id] != n {
					t.Errorf("query %s: %v in syslog, %v in stderr", id, n, ref[id])
				}
			}
			if c.complete && len(got) != len(ref) {
				t.Errorf("%d queries in syslog, %d in stderr", len(got), len(ref))
			}
		})
	}
}

// TestRegression_CNPGKubectlLogs pins the report of a real CloudNativePG
// pod log (kubectl logs, JSON records mixed with instance-manager lines).
func TestRegression_CNPGKubectlLogs(t *testing.T) {
	doc := runJSON(t, "testdata/cnpg/cnpg-audit-lab.jsonl")
	if got := numberAt(doc, "summary", "total_logs"); got != 1337 {
		t.Errorf("total_logs = %v, want 1337", got)
	}
	if got := numberAt(doc, "sql_performance", "total_queries_parsed"); got != 1289 {
		t.Errorf("queries = %v, want 1289", got)
	}
	if got := eventCounts(doc)["ERROR"]; got != 2 {
		t.Errorf("errors = %v, want 2", got)
	}
}

// errorPatterns lists the ID, SQLSTATE class and count of each error
// pattern of an --errors report, and counts the patterns per class.
func errorPatterns(doc map[string]any) (patterns string, perClass map[string]int) {
	var list []string
	perClass = map[string]int{}
	top, _ := doc["top_events"].([]any)
	for _, e := range top {
		m := e.(map[string]any)
		class, _ := m["sql_state_class"].(string)
		list = append(list, fmt.Sprintf("%v/%s/%v", m["id"], class, m["count"]))
		perClass[class]++
	}
	sort.Strings(list)
	return strings.Join(list, " "), perClass
}

// TestRegression_ErrorClassesWhateverTheFormat runs the same nine errors
// logged by a real PostgreSQL as CSV, JSON, stderr with %e in the prefix
// and stderr with log_error_verbosity = verbose: each gives the same
// SQLSTATE classes. The verbose log keeps the SQLSTATE ahead of the
// message, so its patterns get other IDs: only the classes are compared.
func TestRegression_ErrorClassesWhateverTheFormat(t *testing.T) {
	ref, refClasses := errorPatterns(mustJSON(t, runHarness(t, false, "testdata/error_classes/error_classes.csv", "--errors", "--json")))
	if len(refClasses) == 0 {
		t.Fatal("no error pattern read from error_classes.csv")
	}
	for _, f := range []string{"error_classes.json", "error_classes_loglineprefix.log", "error_classes_verbose.log"} {
		got, classes := errorPatterns(mustJSON(t, runHarness(t, false, filepath.Join("testdata/error_classes", f), "--errors", "--json")))
		if jsonOf(classes) != jsonOf(refClasses) {
			t.Errorf("%s: classes %v, want %v as in the CSV log", f, classes, refClasses)
		}
		if f != "error_classes_verbose.log" && got != ref {
			t.Errorf("%s: patterns %s, want %s as in the CSV log", f, got, ref)
		}
	}
}
