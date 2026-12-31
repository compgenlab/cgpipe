package plan

import (
	"strings"
	"testing"
)

// whys renders each planned target's reason, in step order: "a.txt: output a.txt is missing".
func whys(pl *Plan) []string {
	var out []string
	for _, s := range pl.Steps {
		targets := s.Members
		if s.Target != nil {
			targets = append(targets, s.Target)
		}
		for _, t := range targets {
			out = append(out, Label(t)+": "+pl.Why[t])
		}
	}
	return out
}

func wantWhys(t *testing.T, pl *Plan, want ...string) {
	t.Helper()
	got := whys(pl)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("reasons:\n got: %s\nwant: %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

func TestWhyMissingOutput(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir}),
		"a.txt: output a.txt is missing",
		"b.txt: input a.txt will be rebuilt")
}

func TestWhyNewerInput(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "a.txt", "b.txt", "raw.txt") // raw.txt is newest
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir}),
		"a.txt: input raw.txt is newer than output a.txt",
		"b.txt: input a.txt will be rebuilt")

	dir = t.TempDir()
	files(t, dir, "raw.txt", "b.txt", "a.txt") // a.txt is newer than b.txt
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir}),
		"b.txt: input a.txt is newer than output b.txt")
}

func TestWhyForce(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt", "a.txt", "b.txt")
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Force: true}),
		"a.txt: forced (-force)",
		"b.txt: input a.txt will be rebuilt")
}

func TestWhyTempLookThrough(t *testing.T) {
	// src.txt is newer than final.txt; t.txt (temp) was cleaned up, so final.txt
	// compares against src.txt through it, and t.txt is rebuilt because final.txt
	// needs it.
	dir := t.TempDir()
	files(t, dir, "final.txt", "src.txt")
	wantWhys(t, mustPlan(t, prog(t, tempChain), Options{Dir: dir}),
		"t.txt: temp output t.txt is missing and final.txt needs it",
		"final.txt: input src.txt (through temp t.txt) is newer than output final.txt")

	dir = t.TempDir()
	files(t, dir, "src.txt")
	wantWhys(t, mustPlan(t, prog(t, tempChain), Options{Dir: dir}),
		"t.txt: temp output t.txt is missing and final.txt needs it",
		"final.txt: output final.txt is missing")
}

func TestWhyLedger(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	isActive, _ := probe("J1")
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"a.txt": "J1"}, IsActive: isActive}),
		"a.txt: output a.txt is missing",
		"b.txt: input a.txt is still being built by active job J1")

	dir = t.TempDir()
	isActive, _ = probe("J9")
	wantWhys(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"raw.txt": "J9"}, IsActive: isActive}),
		"a.txt: input raw.txt is not built yet (owned by active job J9)",
		"b.txt: input a.txt will be rebuilt")
}

func TestExplainOutput(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	isActive, _ := probe("J1")
	pl := mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"a.txt": "J1"}, IsActive: isActive})
	var b strings.Builder
	if err := Explain(&b, pl); err != nil {
		t.Fatal(err)
	}
	want := `reuse a.txt (active job J1)
    why: output a.txt is missing
run b.txt
    why: input a.txt is still being built by active job J1
    after: a.txt (active job J1)
1 job to run, 1 job reused
`
	if b.String() != want {
		t.Errorf("explain:\n%s\nwant:\n%s", b.String(), want)
	}

	dir = t.TempDir()
	files(t, dir, "raw.txt", "a.txt", "b.txt")
	b.Reset()
	if err := Explain(&b, mustPlan(t, prog(t, chain), Options{Dir: dir})); err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != "nothing to do: everything is up to date\n" {
		t.Errorf("explain up to date: %q", got)
	}
}

// An input an earlier workflow stage will produce is coming: no "no rule to
// make" error, a dependency on its job when it has one, and the reason names
// the stage.
func TestPendingFromEarlierStage(t *testing.T) {
	dir := t.TempDir() // raw.txt doesn't exist: the earlier stage will produce it
	pl := mustPlan(t, prog(t, chain), Options{Dir: dir, Pending: map[string]Pending{"raw.txt": {Stage: "prep", JobID: "J7"}}})
	want(t, pl, "job a.txt <- ext:J7", "job b.txt <- a.txt")
	wantWhys(t, pl,
		"a.txt: input raw.txt will be produced by stage prep (job J7)",
		"b.txt: input a.txt will be rebuilt")

	// No job id (shell runner, -explain): still coming, but nothing to depend on.
	pl = mustPlan(t, prog(t, chain), Options{Dir: dir, Pending: map[string]Pending{"raw.txt": {Stage: "prep"}}})
	want(t, pl, "job a.txt", "job b.txt <- a.txt")
	wantWhys(t, pl,
		"a.txt: input raw.txt will be produced by stage prep",
		"b.txt: input a.txt will be rebuilt")
}
