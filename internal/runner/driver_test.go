package runner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/parser"
	"github.com/compgenlab/cgpipe/internal/plan"
)

// fakeArrayBackend records every submission. Submit returns J<n>; SubmitArray
// returns base A<n> with per-task ids A<n>_<index>.
type fakeArrayBackend struct {
	n     int
	calls []string // one line per submission, see record
}

func (b *fakeArrayBackend) Submit(t *eval.Target, deps []string) (string, error) {
	b.n++
	id := fmt.Sprintf("J%d", b.n)
	b.calls = append(b.calls, record("job", []*eval.Target{t}, nil, deps, nil)+" = "+id)
	return id, nil
}

func (b *fakeArrayBackend) SubmitArray(members []*eval.Target, indices []int, deps, aftercorr []string) (map[*eval.Target]string, string, error) {
	b.n++
	base := fmt.Sprintf("A%d", b.n)
	ids := map[*eval.Target]string{}
	for i, m := range members {
		ids[m] = fmt.Sprintf("%s_%d", base, indices[i])
	}
	b.calls = append(b.calls, record("array", members, indices, deps, aftercorr)+" = "+base)
	return ids, base, nil
}

func (b *fakeArrayBackend) PostSubmit(*eval.Target, string) error { return nil }

// record renders one submission, e.g.
// "array calls[3] afterok=O_1,O_2 aftercorr=A1". Dependency ids are sorted, since
// their order carries no meaning.
func record(kind string, ts []*eval.Target, indices []int, deps, aftercorr []string) string {
	name, _, _ := strings.Cut(ts[0].Outputs[0], ".") // calls.chr1.vcf -> calls
	s := kind + " " + name
	if indices != nil {
		var is []string
		for _, i := range indices {
			is = append(is, fmt.Sprint(i))
		}
		s += "[" + strings.Join(is, ",") + "]"
	}
	if len(deps) > 0 {
		s += " afterok=" + sorted(deps)
	}
	if len(aftercorr) > 0 {
		s += " aftercorr=" + sorted(aftercorr)
	}
	return s
}

func sorted(ids []string) string {
	c := append([]string(nil), ids...)
	sort.Strings(c)
	return strings.Join(c, ",")
}

type fakeLedger map[string]string

func (l fakeLedger) OwnerOf(out string) (string, bool, error) {
	id, ok := l[out]
	return id, ok, nil
}

func activeSet(ids ...string) func(string) bool {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	return func(id string) bool { return set[id] }
}

// build runs src through plan + executor on a fakeArrayBackend, in a directory
// holding the given files, and returns the recorded submissions.
func build(t *testing.T, src string, onDisk []string, led fakeLedger, active ...string) []string {
	t.Helper()
	f, err := parser.Parse(src, "t.cgp")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	p, err := eval.Run(f, eval.Options{Out: io.Discard})
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	dir := t.TempDir()
	for _, n := range onDisk {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b := &fakeArrayBackend{}
	opts := Options{Dir: dir, Cache: plan.NewCache()}
	if led != nil {
		opts.Ledger, opts.IsActive = led, activeSet(active...)
	}
	if err := Build(p, b, opts); err != nil {
		t.Fatalf("build: %v", err)
	}
	return b.calls
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("submissions:\n got: %s\nwant: %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

// Scatter (array `call`) → gather (`merge`).
const fanIn = `
chroms = ["chr1", "chr2", "chr3"]
calls  = []
for c in chroms with i {
    calls += "calls.${c}.vcf"
    calls.${c}.vcf: aligned.bam {{
        job.array = i
        job.name  = "call"
        --
        call ${c}
    }}
}
merged.vcf: @{calls} {{
    job.name = "merge"
    --
    merge
}}
@default: merged.vcf
`

// Scatter (array `call`) → element-wise array (`filt`): filt task i needs call task i.
const elementWise = `
chroms = ["chr1", "chr2", "chr3"]
outs   = []
for c in chroms with i {
    outs += "filt.${c}.vcf"
    calls.${c}.vcf: aligned.bam {{
        job.array = i
        job.name  = "call"
        --
        call ${c}
    }}
    filt.${c}.vcf: calls.${c}.vcf {{
        job.array = i
        job.name  = "filt"
        --
        filt ${c}
    }}
}
@default: @{outs}
`

// Ledger owners for the three call outputs (tasks of an earlier array, O).
var callOwners = fakeLedger{"calls.chr1.vcf": "O_1", "calls.chr2.vcf": "O_2", "calls.chr3.vcf": "O_3"}

func TestFanInNoReuse(t *testing.T) {
	expect(t, build(t, fanIn, []string{"aligned.bam"}, nil),
		"array calls[1,2,3] = A1",
		"job merged afterok=A1 = J2")
}

// #14: the gather must also wait on the reused tasks, not only the new array.
func TestFanInPartialReuse(t *testing.T) {
	expect(t, build(t, fanIn, []string{"aligned.bam"}, callOwners, "O_1", "O_2"),
		"array calls[3] = A1",
		"job merged afterok=A1,O_1,O_2 = J2")
}

func TestFanInAllReused(t *testing.T) {
	expect(t, build(t, fanIn, []string{"aligned.bam"}, callOwners, "O_1", "O_2", "O_3"),
		"job merged afterok=O_1,O_2,O_3 = J1")
}

// A sparse restart (chr2 up to date) wires per-task ids, not the base id.
func TestFanInSparse(t *testing.T) {
	expect(t, build(t, fanIn, []string{"aligned.bam", "calls.chr2.vcf"}, nil),
		"array calls[1,3] = A1",
		"job merged afterok=A1_1,A1_3 = J2")
}

func TestElementWiseNoReuse(t *testing.T) {
	expect(t, build(t, elementWise, []string{"aligned.bam"}, nil),
		"array calls[1,2,3] = A1",
		"array filt[1,2,3] aftercorr=A1 = A2")
}

// #14: filt tasks whose call partner was reused can't use aftercorr on the new
// array; they go in a second array that waits on the reused tasks.
func TestElementWisePartialReuseUpstream(t *testing.T) {
	expect(t, build(t, elementWise, []string{"aligned.bam"}, callOwners, "O_1", "O_2"),
		"array calls[3] = A1",
		"array filt[1,2] afterok=O_1,O_2 = A2",
		"array filt[3] aftercorr=A1 = A3")
}

// Every call partner reused: no new call array, so no aftercorr at all.
func TestElementWiseAllReusedUpstream(t *testing.T) {
	expect(t, build(t, elementWise, []string{"aligned.bam"}, callOwners, "O_1", "O_2", "O_3"),
		"array filt[1,2,3] afterok=O_1,O_2,O_3 = A1")
}

// A reused filt task is not submitted, and its dependencies don't shape the rest.
func TestElementWisePartialReuseBothSides(t *testing.T) {
	led := fakeLedger{"calls.chr1.vcf": "O_1", "calls.chr2.vcf": "O_2", "calls.chr3.vcf": "O_3", "filt.chr1.vcf": "F_1"}
	expect(t, build(t, elementWise, []string{"aligned.bam"}, led, "O_1", "O_2", "F_1"),
		"array calls[3] = A1",
		"array filt[2] afterok=O_2 = A2",
		"array filt[3] aftercorr=A1 = A3")
}

// A gather over a split array waits on both halves.
func TestFanInOverSplitArray(t *testing.T) {
	src := elementWise + `
merged.vcf: @{outs} {{
    job.name = "merge"
    --
    merge
}}
@default: merged.vcf
`
	expect(t, build(t, src, []string{"aligned.bam"}, callOwners, "O_1", "O_2"),
		"array calls[3] = A1",
		"array filt[1,2] afterok=O_1,O_2 = A2",
		"array filt[3] aftercorr=A1 = A3",
		"job merged afterok=A2,A3 = J4")
}

// Produced reports every output of a job that ran or was reused, with its job
// id, so a workflow can hand it to later stages.
func TestProducedOutputs(t *testing.T) {
	f, err := parser.Parse(fanIn, "t.cgp")
	if err != nil {
		t.Fatal(err)
	}
	p, err := eval.Run(f, eval.Options{Out: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aligned.bam"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	produced := map[string]string{}
	err = Build(p, &fakeArrayBackend{}, Options{Dir: dir, Cache: plan.NewCache(),
		Ledger: callOwners, IsActive: activeSet("O_1"), Produced: produced})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"calls.chr1.vcf": "O_1", // reused
		"calls.chr2.vcf": "A1_2",
		"calls.chr3.vcf": "A1_3",
		"merged.vcf":     "J2",
	}
	if !reflect.DeepEqual(produced, want) {
		t.Errorf("produced = %v, want %v", produced, want)
	}
}
