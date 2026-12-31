package main

import (
	"os"
	"strings"
	"testing"
)

// renderSub runs `cgp sub` in dry-run mode against a scheduler and returns the
// rendered submission script (the same path a real submit would pipe to stdin).
func renderSub(t *testing.T, args ...string) string {
	t.Helper()
	full := append([]string{"sub", "-dr"}, args...)
	return captureStdout(t, func() int { return run(full) })
}

// --custom appends verbatim scheduler directive lines, in order and repeatable.
func TestSubCustomDirectives(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "slurm",
		"--custom", "-A foo", "--custom", "--exclusive",
		"-o", "out.bam", "echo", "hi")
	for _, want := range []string{"#SBATCH -A foo", "#SBATCH --exclusive"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n--- got ---\n%s", want, out)
		}
	}
	// Repeatable and ordered: the first --custom precedes the second.
	if i, j := strings.Index(out, "#SBATCH -A foo"), strings.Index(out, "#SBATCH --exclusive"); i < 0 || j < 0 || i > j {
		t.Errorf("custom directives out of order (i=%d j=%d)\n%s", i, j, out)
	}
}

// The portable named flags map to the right per-scheduler directive on slurm.
func TestSubNamedSettingsSlurm(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "slurm",
		"--account", "acct1", "--queue", "bigmem", "--gpu", "2", "--mail", "me@x.com",
		"-o", "out.bam", "echo", "hi")
	for _, want := range []string{
		"#SBATCH -A acct1",
		"#SBATCH -p bigmem",
		"#SBATCH --gres=gpu:2",
		"#SBATCH --mail-user=me@x.com",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n--- got ---\n%s", want, out)
		}
	}
}

// The same named flags are portable: on PBS they render with the PBS prefix and
// PBS's own flag spellings (account -A, queue -q), proving the settings are not
// slurm-specific. --custom is likewise emitted with the scheduler's prefix.
func TestSubNamedSettingsPBS(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "pbs",
		"--account", "acct1", "--queue", "bigmem", "--custom", "-l feature=hpc",
		"-o", "out.bam", "echo", "hi")
	for _, want := range []string{
		"#PBS -A acct1",
		"#PBS -q bigmem",
		"#PBS -l feature=hpc",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n--- got ---\n%s", want, out)
		}
	}
}

// On the batchq runner the named settings route through batchq's generic
// passthrough rather than a native flag: account/queue become `-custom
// key=value` details (batchq's SLURM proxy maps them to -A/-p) and gpu becomes a
// `-resource` requirement (mapped to --gres=gpu:N downstream). cgp's `queue` is
// batchq/SLURM's `partition`.
func TestSubNamedSettingsBatchq(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "batchq",
		"--account", "lab123", "--queue", "highmem", "--gpu", "2",
		"-o", "out.bam", "echo", "hi")
	for _, want := range []string{
		"#BATCHQ -custom account=lab123",
		"#BATCHQ -custom partition=highmem",
		"#BATCHQ -resource gpu=2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n--- got ---\n%s", want, out)
		}
	}
}

// A fan-out file name is data, never code. A name containing $(…) or ${…} must
// not run or resolve when the job is rendered (even under -dr), and shell
// metacharacters in it must not split the job's command.
func TestSubFanOutFileNameIsQuoted(t *testing.T) {
	t.Chdir(t.TempDir())
	marker := "rendered-marker"
	evil := "x$(touch " + marker + ")${HOME};y z.fq"
	out := renderSub(t, "-r", "slurm", "gzip", "-c", "{}", "--", evil)
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("$(…) in a fan-out file name ran at render time")
	}
	want := "gzip -c 'x$(touch " + marker + ")${HOME};y z.fq'"
	if !strings.Contains(out, want) {
		t.Errorf("want the file name single-quoted, verbatim:\n  %s\n--- got ---\n%s", want, out)
	}
}

// An ordinary file name renders unquoted, exactly as before.
func TestSubFanOutPlainFileNameUnchanged(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "slurm", "gzip", "-c", "{}", "--", "data/s1.fq")
	if !strings.Contains(out, "gzip -c data/s1.fq") {
		t.Errorf("plain file name changed:\n%s", out)
	}
}

// Placeholder variants are quoted too, and the text around them is untouched.
func TestSubFanOutPlaceholderVariantsQuoted(t *testing.T) {
	t.Chdir(t.TempDir())
	out := renderSub(t, "-r", "slurm", "cp", "{}", "{@.fq}.bak", "--", "in dir/a b.fq")
	if !strings.Contains(out, "cp 'in dir/a b.fq' 'a b'.bak") {
		t.Errorf("placeholder variants not quoted as expected:\n%s", out)
	}
}
