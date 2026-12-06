package quellog_test

import (
	"path/filepath"
	"testing"
)

// samples/ is the public showcase of quellog: every command its README
// gives must run and show the section of its tool, and every form of pg1's
// log must give the same report. No figure is pinned here: the fixtures of
// testdata/ pin them.

// samplesFiles expands patterns in samples/, failing on one that matches
// nothing.
func samplesFiles(t *testing.T, patterns ...string) []string {
	t.Helper()
	var files []string
	for _, p := range patterns {
		matches, err := filepath.Glob(filepath.Join("../samples", p))
		if err != nil || len(matches) == 0 {
			t.Fatalf("samples/%s matches no file", p)
		}
		files = append(files, matches...)
	}
	return files
}

// TestSamples_ReadmeCommands runs the commands of samples/README.md.
func TestSamples_ReadmeCommands(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		sections []string
	}{
		{"postgresql", []string{"postgresql.log"}, nil},
		{"pgbouncer", []string{"postgresql.log", "pgbouncer.log"}, []string{"pgbouncer"}},
		{"pgbackrest", []string{"postgresql.log", "pitr-postgresql.log", "pgbackrest-*.log"}, []string{"pgbackrest"}},
		{"patroni", []string{"postgresql*.log", "patroni-*.log"}, []string{"patroni"}},
		{"everything", []string{"postgresql*.log", "pitr-postgresql.log", "pgbouncer.log", "pgbackrest-*.log", "patroni-*.log"}, []string{"pgbouncer", "pgbackrest", "patroni"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := samplesFiles(t, c.patterns...)
			runHarness(t, false, files...)
			doc := runJSON(t, files...)
			if len(syslogQueries(doc)) == 0 {
				t.Error("no query in the SQL report")
			}
			for _, s := range c.sections {
				if _, ok := doc[s]; !ok {
					t.Errorf("no %s section", s)
				}
			}
		})
	}
}

// totalQueries sums the counts of doc's SQL report.
func totalQueries(doc map[string]any) (n float64) {
	for _, c := range syslogQueries(doc) {
		n += c
	}
	return n
}

// TestSamples_EveryFormOfTheSameLog pins that pg1's log gives the same
// report whatever its format or packaging. Packaged stderr gives the same
// queries and events. The rsyslog file gives the same queries; its events
// also count the point-in-time restore instance, run on the same host. CSV
// and JSON give as many queries and events, but their parsers still add a
// statement's DETAIL (parameters, prepare) to its text, so their query IDs
// differ: compare the IDs too once that is fixed.
func TestSamples_EveryFormOfTheSameLog(t *testing.T) {
	ref := runJSON(t, "../samples/postgresql.log")
	queries, events := jsonOf(syslogQueries(ref)), jsonOf(eventCounts(ref))
	if len(syslogQueries(ref)) == 0 {
		t.Fatal("no query read from postgresql.log")
	}
	for _, f := range []string{"postgresql.log.gz", "postgresql.log.zst", "postgresql.tar.gz", "postgresql.zip",
		"syslog-rsyslog-debian.log", "postgresql.csv", "postgresql.json"} {
		t.Run(f, func(t *testing.T) {
			doc := runJSON(t, filepath.Join("../samples", f))
			switch f {
			case "postgresql.csv", "postgresql.json":
				if got, want := totalQueries(doc), totalQueries(ref); got != want {
					t.Errorf("%v queries, want %v as in postgresql.log", got, want)
				}
			default:
				if jsonOf(syslogQueries(doc)) != queries {
					t.Error("queries differ from postgresql.log")
				}
			}
			if f != "syslog-rsyslog-debian.log" {
				if got := jsonOf(eventCounts(doc)); got != events {
					t.Errorf("events %s, want %s as in postgresql.log", got, events)
				}
			}
		})
	}
}

// TestSamples_OtherPlatforms pins that each capture from another platform
// is read.
func TestSamples_OtherPlatforms(t *testing.T) {
	for _, f := range []string{"syslog-syslogng-debian.log", "syslog-rsyslog-rocky.log", "rds-overnight.log",
		"rds.log", "rds.csv", "rds.json", "cloudsql.log", "cloudsql.json", "cnpg.jsonl"} {
		t.Run(f, func(t *testing.T) {
			doc := runJSON(t, filepath.Join("../samples", f))
			if numberAt(doc, "summary", "total_logs") == 0 {
				t.Error("no entry read")
			}
		})
	}
}
