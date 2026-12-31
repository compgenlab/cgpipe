package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Two projects sharing one ledger each write out/s1.bam. Ownership is per
// absolute path, so each project sees only its own job.
func TestOwnerKeyedByWorkingDir(t *testing.T) {
	ledgerDir := t.TempDir()
	projA, projB := t.TempDir(), t.TempDir()
	l, err := Open(ledgerDir)
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Job{JobID: "A1", WorkingDir: projA, Outputs: []string{"out/s1.bam"}})
	l.Record(Job{JobID: "B1", WorkingDir: projB, Outputs: []string{"out/s1.bam"}})
	l.Close()

	for _, c := range []struct{ dir, want string }{{projA, "A1"}, {projB, "B1"}} {
		t.Chdir(c.dir)
		r, err := OpenRead(ledgerDir)
		if err != nil {
			t.Fatal(err)
		}
		if got := owner(t, r, "out/s1.bam"); got != c.want {
			t.Errorf("from %s: owner of out/s1.bam = %q, want %q", c.dir, got, c.want)
		}
		if got := owner(t, r, filepath.Join(c.dir, "out/s1.bam")); got != c.want {
			t.Errorf("absolute lookup = %q, want %q", got, c.want)
		}
		if got := r.Rel(filepath.Join(c.dir, "out/s1.bam")); got != "out/s1.bam" {
			t.Errorf("Rel = %q, want out/s1.bam", got)
		}
		r.Close()
	}
}

// A record written before working directories were recorded still resolves by
// its relative path.
func TestOwnerLegacyRelativeRecord(t *testing.T) {
	dir := t.TempDir()
	writeLog(t, dir, "h-1-1-1.jsonl", record{Ts: 1, Job: Job{JobID: "old", Outputs: []string{"x.txt"}}})
	l, err := OpenRead(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := owner(t, l, "x.txt"); got != "old" {
		t.Fatalf("legacy owner = %q, want old", got)
	}
}

// After a failed write, the next record goes to a new file, so it can't be
// glued onto a torn line and lost with it.
func TestRecordRotatesAfterWriteError(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.Record(Job{JobID: "1", Outputs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	l.f.Close() // the next write fails
	if err := l.Record(Job{JobID: "2", Outputs: []string{"b"}}); err == nil {
		t.Fatal("want an error writing to a closed file")
	}
	if err := l.Record(Job{JobID: "3", Outputs: []string{"c"}}); err != nil {
		t.Fatalf("record after a failed write: %v", err)
	}
	r, err := OpenRead(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got := owner(t, r, "c"); got != "3" {
		t.Fatalf("owner c = %q, want 3 (record after the failure lost)", got)
	}
	if n := len(jsonlNames(t, dir)); n != 2 {
		t.Fatalf("log files = %d, want 2 (rotated after the failure)", n)
	}
}

// An over-long or corrupt line is skipped by itself: the records after it in
// the same file are still read.
func TestFoldSkipsBadLineKeepsRest(t *testing.T) {
	dir := t.TempDir()
	good := func(id, out string) string {
		return `{"ts":1,"seq":1,"host":"h","pid":1,"job_id":"` + id + `","outputs":["` + out + `"]}` + "\n"
	}
	content := good("1", "a") + strings.Repeat("x", maxLine+10) + "\n" + "{not json\n" + good("2", "b")
	if err := os.WriteFile(filepath.Join(dir, "h-1-1-1.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := OpenRead(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got := owner(t, l, "b"); got != "2" {
		t.Fatalf("owner b = %q, want 2 (records after a bad line lost)", got)
	}
}

// Vacuum leaves a recently written log from another host in place (its writer
// may still be appending), and removes it once it's been idle for the grace
// period.
func TestVacuumKeepsRecentRemoteLog(t *testing.T) {
	dir := t.TempDir()
	remote := "otherhost-4242-1-1.jsonl"
	writeLog(t, dir, remote, record{Ts: 1, Host: "otherhost", Pid: 4242, Job: Job{JobID: "r1", Outputs: []string{"/x"}}})
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.Vacuum(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, remote)); err != nil {
		t.Fatalf("recent remote log removed: %v", err)
	}
	old := time.Now().Add(-2 * vacuumGrace)
	if err := os.Chtimes(filepath.Join(dir, remote), old, old); err != nil {
		t.Fatal(err)
	}
	if err := l.Vacuum(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, remote)); !os.IsNotExist(err) {
		t.Fatalf("idle remote log kept after the grace period (err=%v)", err)
	}
	if got := owner(t, l, "/x"); got != "r1" {
		t.Fatalf("owner after vacuum = %q, want r1", got)
	}
}
