package cmd

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// TestOnceHandlerDoesNotRepeatNotices pins what --follow prints over three
// cycles reading the same files: each detection notice once, a notice about
// another file still, and every error every time. A notice silenced on the
// way (inputs sorted quietly) is printed when it really comes.
func TestOnceHandlerDoesNotRepeatNotices(t *testing.T) {
	var out bytes.Buffer
	plain := slog.New(newPrettyHandler(&out, slog.LevelInfo))
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(newOnceHandler(plain.Handler())))

	for range 3 {
		quietly(func() { slog.Info("detected pgBouncer format", "file", "pgbouncer.log") })
		slog.Info("detected pgBouncer format", "file", "pgbouncer.log")
		slog.Info("detected stderr/syslog format (unknown extension)", "file", "postgresql.log.1")
		slog.Error("unknown log format", "file", "notes.txt")
	}
	slog.Info("detected stderr/syslog format (unknown extension)", "file", "postgresql.log.2")

	got := out.String()
	for line, want := range map[string]int{
		"[INFO] detected pgBouncer format file=pgbouncer.log\n":                            1,
		"[INFO] detected stderr/syslog format (unknown extension) file=postgresql.log.1\n": 1,
		"[ERROR] unknown log format file=notes.txt\n":                                      3,
		"[INFO] detected stderr/syslog format (unknown extension) file=postgresql.log.2\n": 1,
	} {
		if n := strings.Count(got, line); n != want {
			t.Errorf("%q printed %d times, want %d; output:\n%s", strings.TrimSpace(line), n, want, got)
		}
	}
}
