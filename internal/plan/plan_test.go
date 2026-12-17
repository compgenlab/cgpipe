package plan

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/parser"
)

// prog parses and evaluates a pipeline.
func prog(t *testing.T, src string) *eval.Program {
	t.Helper()
	f, err := parser.Parse(src, "t.cgp")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	p, err := eval.Run(f, eval.Options{Out: io.Discard})
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	return p
}

// files creates each named file in dir; a file listed later gets a later mtime
// (one hour apart), so order expresses "newer than".
func files(t *testing.T, dir string, names ...string) {
	t.Helper()
	base := time.Now().Add(-24 * time.Hour)
	for i, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
}

func mustPlan(t *testing.T, p *eval.Program, opts Options) *Plan {
	t.Helper()
	pl, err := Build(p, opts)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return pl
}

// summary renders a plan one line per step, e.g. "job b.txt <- a.txt",
// "reuse b.txt = J1", "array calls.1.vcf,calls.3.vcf", "@setup".
func summary(pl *Plan) []string {
	var out []string
	for _, s := range pl.Steps {
		switch s.Kind {
		case Job, Opportunistic:
			line := "job " + Label(s.Target)
			if s.Kind == Opportunistic {
				line = "opportunistic " + strings.Join(s.Target.Inputs, ",")
			}
			if d := deps(s.Deps); d != "" {
				line += " <- " + d
			}
			out = append(out, line)
		case Special:
			out = append(out, Label(s.Target))
		case Reuse:
			out = append(out, "reuse "+Label(s.Target)+" = "+s.JobID)
		case Array:
			var ms []string
			for _, m := range s.Members {
				name := Label(m)
				if id, ok := s.Reused[m]; ok {
					name += "=" + id
				}
				ms = append(ms, name)
			}
			out = append(out, "array "+strings.Join(ms, ","))
		}
	}
	return out
}

func deps(ds []Dep) string {
	var ss []string
	for _, d := range ds {
		if d.Producer != nil {
			ss = append(ss, Label(d.Producer))
		} else {
			ss = append(ss, "ext:"+d.JobID)
		}
	}
	return strings.Join(ss, ",")
}

func want(t *testing.T, pl *Plan, steps ...string) {
	t.Helper()
	got := summary(pl)
	if len(steps) == 0 {
		steps = nil
	}
	if !reflect.DeepEqual(got, steps) {
		t.Fatalf("plan steps:\n  got  %q\n  want %q", got, steps)
	}
}

const chain = `a.txt: raw.txt {{
    cp ${input} ${output}
}}
b.txt: a.txt {{
    cp ${input} ${output}
}}
@default: b.txt`

func TestMissingOutputsPlanTheChain(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir}),
		"job a.txt", "job b.txt <- a.txt")
}

func TestUpToDatePlansNothing(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt", "a.txt", "b.txt")
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir}))
}

func TestNewerInputCascades(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "a.txt", "b.txt", "raw.txt") // raw.txt is newest
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir}),
		"job a.txt", "job b.txt <- a.txt")
}

func TestForceRebuildsEverything(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt", "a.txt", "b.txt")
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Force: true}),
		"job a.txt", "job b.txt <- a.txt")
}

func TestIgnoreMtime(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "a.txt", "b.txt", "raw.txt") // raw.txt newest, but outputs exist
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, IgnoreMtime: true}))

	// a missing output still runs, and so does everything downstream of it
	os.Remove(filepath.Join(dir, "a.txt"))
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, IgnoreMtime: true}),
		"job a.txt", "job b.txt <- a.txt")
}

const tempChain = `^t.txt: src.txt {{
    cp ${input} ${output}
}}
final.txt: t.txt {{
    cp ${input} ${output}
}}
@default: final.txt`

// A missing temp output isn't stale on its own; it is rebuilt only when a
// downstream job that needs it runs.
func TestTempLookThrough(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "src.txt", "final.txt") // t.txt was cleaned up; final is current
	want(t, mustPlan(t, prog(t, tempChain), Options{Dir: dir}))

	dir = t.TempDir()
	files(t, dir, "final.txt", "src.txt") // src.txt is newer: final must rerun, so t.txt is needed
	want(t, mustPlan(t, prog(t, tempChain), Options{Dir: dir}),
		"job t.txt", "job final.txt <- t.txt")
}

func TestRuleChoiceFirstSatisfiable(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "reads.sam")
	pl := mustPlan(t, prog(t, `out.bam: reads.fastq {{
    align ${input} > ${output}
}}
out.bam: reads.sam {{
    convert ${input} > ${output}
}}`), Options{Dir: dir})
	want(t, pl, "job out.bam")
	if in := pl.Steps[0].Target.Inputs; !reflect.DeepEqual(in, []string{"reads.sam"}) {
		t.Fatalf("chose the rule with inputs %v, want [reads.sam]", in)
	}
}

// A multi-output wildcard rule is instantiated once per stem: both outputs come
// from one job.
func TestWildcardSiblingsShareOneJob(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "x.in")
	want(t, mustPlan(t, prog(t, `%.a %.b: %.in {{
    split ${input}
}}`), Options{Dir: dir, Goals: []string{"x.a", "x.b"}}),
		"job x.a x.b")
}

const arrayPipe = `chroms = ["c1", "c2", "c3"]
calls  = []
for c in chroms with i {
    calls += "calls.${c}.vcf"
    calls.${c}.vcf: aligned.bam {{
        job.array = i
        --
        call ${c} > ${output}
    }}
}
merged.vcf: @{calls} {{
    concat ${input} > ${output}
}}
@default: merged.vcf`

// job.array members are grouped into one step, and only stale members are in it
// (sparse restart).
func TestArrayGroupedAndSparse(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "aligned.bam", "calls.c2.vcf")
	pl := mustPlan(t, prog(t, arrayPipe), Options{Dir: dir})
	want(t, pl,
		"array calls.c1.vcf,calls.c3.vcf",
		"job merged.vcf <- calls.c1.vcf,calls.c3.vcf")
	if got := pl.Steps[0].Indices; !reflect.DeepEqual(got, []int{1, 3}) {
		t.Fatalf("array indices %v, want [1 3]", got)
	}
	if g := pl.Steps[0].Group; len(g.Members) != 3 || pl.ArrayOf[g.Members[1]] != g {
		t.Fatalf("group should hold all 3 members and be indexed in ArrayOf")
	}
}

func TestOpportunisticOnlyWhenInputsAvailable(t *testing.T) {
	src := `a.txt: raw.txt {{
    cp ${input} ${output}
}}
: a.txt {{
    echo cleanup
}}
: never.txt {{
    echo never
}}
@default: a.txt`
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	// a.txt is produced this build → available; never.txt is not → skipped
	want(t, mustPlan(t, prog(t, src), Options{Dir: dir}),
		"job a.txt", "opportunistic a.txt <- a.txt")
}

func TestSetupAndTeardownBracketTheGoals(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	want(t, mustPlan(t, prog(t, `@setup {{
    mkdir -p logs
}}
@teardown {{
    echo done
}}
`+chain), Options{Dir: dir}),
		"@setup", "job a.txt", "job b.txt <- a.txt", "@teardown")
}

// Planning errors come back before any step is produced.
func TestErrors(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"no rule to make": chain, // raw.txt missing, nothing makes it
		"dependency cycle": `a.txt: b.txt {{
    x
}}
b.txt: a.txt {{
    x
}}
@default: a.txt`,
	}
	for wantErr, src := range cases {
		pl, err := Build(prog(t, src), Options{Dir: dir})
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("want error %q, got %v", wantErr, err)
		}
		if pl != nil {
			t.Errorf("%s: a failed plan must not return steps", wantErr)
		}
	}
}

// fakeLedger maps an output to the job that last produced it.
type fakeLedger map[string]string

func (l fakeLedger) OwnerOf(out string) (string, bool, error) {
	id, ok := l[out]
	return id, ok, nil
}

// probe returns an IsActive that reports the given job ids active, counting
// calls per id.
func probe(active ...string) (func(string) bool, map[string]int) {
	calls := map[string]int{}
	set := map[string]bool{}
	for _, a := range active {
		set[a] = true
	}
	return func(id string) bool { calls[id]++; return set[id] }, calls
}

// A stale job whose output is owned by an active ledger job is reused, not run;
// downstream jobs still depend on it.
func TestLedgerReuse(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	isActive, _ := probe("J1")
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"a.txt": "J1"}, IsActive: isActive}),
		"reuse a.txt = J1", "job b.txt <- a.txt")
}

func TestLedgerInactiveOwnerIsNotReused(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "raw.txt")
	isActive, _ := probe() // nothing active
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"a.txt": "J1"}, IsActive: isActive}),
		"job a.txt", "job b.txt <- a.txt")
}

// A missing input with no rule, owned by an active ledger job (e.g. an earlier
// stage still queued), becomes a dependency on that job instead of an error.
func TestLedgerExternalInput(t *testing.T) {
	dir := t.TempDir()
	isActive, _ := probe("J9")
	want(t, mustPlan(t, prog(t, chain), Options{Dir: dir, Ledger: fakeLedger{"raw.txt": "J9"}, IsActive: isActive}),
		"job a.txt <- ext:J9", "job b.txt <- a.txt")
}

// A job owning many outputs (here every array task's output) is probed once.
func TestIsActiveMemoized(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "aligned.bam")
	isActive, calls := probe("A1")
	led := fakeLedger{"calls.c1.vcf": "A1", "calls.c2.vcf": "A1", "calls.c3.vcf": "A1", "merged.vcf": "A1"}
	pl := mustPlan(t, prog(t, arrayPipe), Options{Dir: dir, Ledger: led, IsActive: isActive})
	want(t, pl, "array calls.c1.vcf=A1,calls.c2.vcf=A1,calls.c3.vcf=A1", "reuse merged.vcf = A1")
	if calls["A1"] != 1 {
		t.Fatalf("A1 probed %d times, want 1", calls["A1"])
	}
}

// Without a ledger there are no lookups: a missing input is an error.
func TestNoLedgerNoLookups(t *testing.T) {
	if _, err := Build(prog(t, chain), Options{Dir: t.TempDir()}); err == nil {
		t.Fatal("want a no-rule error without a ledger")
	}
}

// Graph lists the reachable jobs with the same rule choice as Build, and never
// fails on an input that doesn't exist.
func TestGraph(t *testing.T) {
	dir := t.TempDir()
	files(t, dir, "reads.sam")
	jobs := Graph(prog(t, `out.bam: reads.fastq {{
    align ${input} > ${output}
}}
out.bam: reads.sam {{
    convert ${input} > ${output}
}}
final.txt: out.bam missing.txt {{
    x
}}
unrelated.txt: other.txt {{
    x
}}
@default: final.txt`), Options{Dir: dir})
	var got []string
	for _, j := range jobs {
		got = append(got, Label(j)+" <- "+strings.Join(j.Inputs, ","))
	}
	sort.Strings(got)
	wantJobs := []string{"final.txt <- out.bam,missing.txt", "out.bam <- reads.sam"}
	if !reflect.DeepEqual(got, wantJobs) {
		t.Fatalf("graph jobs\n  got  %q\n  want %q", got, wantJobs)
	}
}
