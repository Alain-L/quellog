package parser

import (
	"bytes"
	"compress/gzip"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGzipAnnouncedUnderOneName pins that the sharding gate and the read
// announce a rotated .gz under the same name, its path: the once-only log
// filter then prints it once. The gate used the bare name, and every .gz
// came out twice.
func TestGzipAnnouncedUnderOneName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "postgresql.log.10.gz")
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte("2026-12-10 09:00:00.000 UTC [101] LOG:  checkpoint starting: time\n"))
	w.Close()
	if err := os.WriteFile(path, gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	var logged bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	SupportsPIDSharding(path)
	InputFormats(path)

	names := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if i := strings.Index(line, " file="); strings.Contains(line, "detected") && i >= 0 {
			names[line[i:]] = true
		}
	}
	if len(names) != 1 {
		t.Errorf("announced under %d names, want 1:\n%s", len(names), logged.String())
	}
}
