package cmd

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestCreateOutputWriterIsAtomic pins that a report replaces the previous one
// only once it is complete: until the closer runs, readers see the old
// report; then the new one, with the old one's permissions and no temporary
// file left. A second closer call does nothing.
func TestCreateOutputWriterIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.html")
	if err := os.WriteFile(path, []byte("old report"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	w, closer, err := createOutputWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "new report")
	if got, _ := os.ReadFile(path); string(got) != "old report" {
		t.Errorf("before the closer, the report reads %q, want the old one", got)
	}
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	if err := closer(); err != nil {
		t.Errorf("second closer call: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new report" {
		t.Errorf("after the closer, the report reads %q", got)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want the old report's -rw-r-----", fi.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files in the directory, want the report alone", len(entries))
	}
}

// TestCreateOutputWriterNewFileMode pins that a new report gets the mode
// os.Create would give it (0666 less the umask), not a temporary file's 0600.
func TestCreateOutputWriterNewFileMode(t *testing.T) {
	dir := t.TempDir()
	ref, err := os.Create(filepath.Join(dir, "reference"))
	if err != nil {
		t.Fatal(err)
	}
	ref.Close()
	path := filepath.Join(dir, "report.json")
	w, closer, err := createOutputWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "{}")
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	want, _ := os.Stat(filepath.Join(dir, "reference"))
	got, _ := os.Stat(path)
	if got.Mode().Perm() != want.Mode().Perm() {
		t.Errorf("mode %v, want %v as os.Create gives", got.Mode().Perm(), want.Mode().Perm())
	}
}

// TestCreateOutputWriterThroughSymlink pins that a report written through a
// symbolic link updates the link's target and leaves the link in place.
func TestCreateOutputWriterThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "served", "report.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(target, []byte("old"), 0o644)
	link := filepath.Join(dir, "report.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	w, closer, err := createOutputWriter(link)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "new")
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
	if got, _ := os.ReadFile(target); string(got) != "new" {
		t.Errorf("the target reads %q, want the new report", got)
	}
}

// TestCreateOutputWriterThroughDanglingSymlink pins the first run through a
// link set up ahead of its target: the report is created where the link
// points, and the link stays. The link used to become the report itself.
func TestCreateOutputWriterThroughDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "served", "report.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "report.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	w, closer, err := createOutputWriter(link)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "new")
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
	if got, _ := os.ReadFile(target); string(got) != "new" {
		t.Errorf("the target reads %q, want the new report", got)
	}
}

// TestCreateOutputWriterKeepsGroup pins that a report replaced by a user of
// its group keeps that group (a report set up as root:www-data 0640 and
// served by the web server), not the user's own.
func TestCreateOutputWriterKeepsGroup(t *testing.T) {
	groups, _ := os.Getgroups()
	other := -1
	for _, g := range groups {
		if g != os.Getegid() {
			other = g
			break
		}
	}
	if other == -1 {
		t.Skip("the user has a single group")
	}
	path := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(path, []byte("old report"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, -1, other); err != nil {
		t.Skip("cannot give the report another group:", err)
	}
	before, _ := os.Stat(path)
	w, closer, err := createOutputWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "new report")
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if got, _ := os.ReadFile(path); string(got) != "new report" {
		t.Errorf("the report reads %q", got)
	}
	if !sameOwner(before, after) {
		t.Errorf("the report changed owner or group: %+v, was %+v", after.Sys(), before.Sys())
	}
}

// TestCreateOutputWriterReadOnlyDirectory pins that a report the directory
// does not let us replace, but that we may overwrite, is written in place.
func TestCreateOutputWriterReadOnlyDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not apply")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	os.WriteFile(path, []byte("old"), 0o644)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	w, closer, err := createOutputWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "new")
	if err := closer(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("the report reads %q, want the new one", got)
	}
}
