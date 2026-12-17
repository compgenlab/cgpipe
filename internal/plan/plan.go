// Package plan walks a pipeline's dependency graph and decides what must run.
//
// Build resolves the goals, picks a producing rule for every output reached
// (instantiating wildcard rules), decides each job's staleness, groups job
// arrays, and returns a Plan: the jobs to run, in dependency order, with the
// upstream jobs each depends on. It never runs or submits anything — executing a
// Plan (handing its steps to a runner and threading job ids) is the runner
// package's job.
package plan

import (
	"fmt"
	"math"
	"strings"

	"github.com/compgenlab/cgpipe/internal/debug"
	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/token"
)

// Options configure a plan.
type Options struct {
	Goals []string // explicit targets; empty => program default / first target
	Dir   string   // working directory for file-existence / mtime checks
	Cache *Cache   // shared stat cache (created per-plan if nil)
	Force bool     // rebuild every target in the goal graph regardless of staleness
	// IgnoreMtime decides staleness by existence only: skip the
	// output-older-than-input check (missing outputs and rebuilt upstreams still
	// trigger a run).
	IgnoreMtime bool
	// Ledger, when set, is consulted for jobs outside this build (a prior run or
	// an earlier workflow stage) that own outputs: a missing input owned by an
	// active job becomes a dependency on that job, and a stale target whose
	// output is owned by an active job reuses it instead of running again. nil
	// means no ledger lookups (e.g. the shell runner).
	Ledger Ledger
	// IsActive reports whether a ledger job is still active in the scheduler
	// (queued or running). Answers are memoized per plan. nil treats every owner
	// as active.
	IsActive func(jobID string) bool
	// Pending lists outputs that an earlier stage of the same workflow will
	// produce (output → its producer). Such an input is treated as coming,
	// like one owned by an active ledger job: a dependency on the producing job
	// when it has an id, and never a "no rule to make" error. It is checked
	// before the ledger, and works without one (under -dr, the shell runner, or
	// a scheduler run with no ledger, where an earlier stage's outputs exist
	// only once its jobs run).
	Pending map[string]Pending
}

// Pending is an output an earlier workflow stage will produce.
type Pending struct {
	Stage string // the stage's name
	JobID string // the job that produces it ("" when there is none, e.g. the shell runner)
}

// Ledger is the read side of the job ledger the plan needs: which job last
// produced an output.
type Ledger interface {
	OwnerOf(output string) (jobID string, ok bool, err error)
}

// Kind is the kind of a plan step.
type Kind int

const (
	// Job runs one target, depending on its upstream jobs (a dependency on every
	// member of an array collapses to the array's base id).
	Job Kind = iota
	// Array runs the stale members of one array group as a single submission.
	Array
	// Opportunistic runs a no-output target after the goals; it depends on the
	// producers of its inputs (never collapsed).
	Opportunistic
	// Special runs @setup / @teardown, with no dependencies.
	Special
	// Reuse stands in for a stale Job whose output is already owned by an active
	// ledger job (JobID): it is not run again, and downstream jobs depend on it.
	Reuse
)

// Dep is one dependency of a step: an in-build producer (whose job id is known
// only once it has run) or a job outside the build, by id.
type Dep struct {
	Producer *eval.Target // in-build producer; nil for an external job
	JobID    string       // external job id (when Producer is nil)
}

// Step is one unit of execution, in dependency order: every in-build producer a
// step depends on appears in an earlier step (or, for an array, the same one).
type Step struct {
	Kind   Kind
	Target *eval.Target // Job / Opportunistic / Special / Reuse
	Deps   []Dep        // Job / Opportunistic
	JobID  string       // Reuse: the active ledger job that owns Target's output

	Group      *ArrayGroup            // Array
	Members    []*eval.Target         // Array: the stale members, in group order
	Indices    []int                  // Array: Members' task indices
	MemberDeps map[*eval.Target][]Dep // Array: each member's dependencies
	// Reused holds the Members already owned by an active ledger job (member →
	// job id); they are not submitted again.
	Reused map[*eval.Target]string
}

// ArrayGroup is a set of targets from one declaration (same source position)
// that each set job.array to their task index — submitted together as one array.
type ArrayGroup struct {
	Name    string // a representative label, for error messages
	Members []*eval.Target
	Index   map[*eval.Target]int
}

// Plan is the result of walking the graph: the steps to execute, in order.
type Plan struct {
	Steps   []Step
	ArrayOf map[*eval.Target]*ArrayGroup // array members → their group
	// Why records, for every target in a step, why it runs (or why it would run,
	// for a reused one): e.g. "output a.txt is missing", "input a.txt is newer
	// than output b.txt". Read by -explain.
	Why map[*eval.Target]string
}

// Build resolves the program's goals and plans the stale targets in dependency
// order.
func Build(p *eval.Program, opts Options) (*Plan, error) {
	w := newWalker(p, opts)
	if err := w.detectArrays(); err != nil {
		return nil, err
	}

	goals := Goals(p, opts.Goals)
	if len(goals) == 0 {
		return nil, fmt.Errorf("no goal to build (no target requested and no @default or first target)")
	}
	debug.Logf(1, "build: %d goal(s): %s", len(goals), strings.Join(goals, " "))

	if p.Setup != nil && p.Setup.HasBody {
		w.emit(Step{Kind: Special, Target: p.Setup})
	}
	for _, g := range goals {
		if err := w.buildGoal(g); err != nil {
			return nil, err
		}
	}
	// Opportunistic jobs run after the goals (but before teardown): each runs only
	// when every input is already available — on disk, produced by a job planned
	// this build, or owned by an external (ledger) job — and is silently skipped
	// otherwise. They never force an input to build.
	for _, opp := range w.opportunistic {
		if w.opportunisticReady(opp) {
			w.emit(Step{Kind: Opportunistic, Target: opp, Deps: w.opportunisticDeps(opp)})
		}
	}
	if p.Teardown != nil && p.Teardown.HasBody {
		w.emit(Step{Kind: Special, Target: p.Teardown})
	}
	return w.plan, nil
}

// Graph returns the jobs reachable from the goals, depth-first (a job before the
// producers of its inputs), with each output's producer chosen exactly as Build
// chooses it — including wildcard instantiation and picking the first rule whose
// inputs can be satisfied. Unlike Build it decides no staleness, so it never
// fails: an input with no producer is simply a source, whether or not it exists
// yet. Used to draw the graph (graphviz, the html report).
func Graph(p *eval.Program, opts Options) []*eval.Target {
	w := newWalker(p, opts)
	var jobs []*eval.Target
	seen := map[string]bool{}
	listed := map[*eval.Target]bool{}
	var visit func(out string)
	visit = func(out string) {
		if seen[out] {
			return
		}
		seen[out] = true
		t := w.producerFor(out)
		if t == nil {
			return // a source
		}
		for _, o := range t.Outputs {
			seen[o] = true
		}
		if !listed[t] {
			listed[t] = true
			jobs = append(jobs, t)
		}
		for _, in := range t.Inputs {
			visit(in)
		}
	}
	for _, g := range Goals(p, opts.Goals) {
		visit(g)
	}
	return jobs
}

// newWalker indexes the program's targets: explicit rules per output (source
// order), wildcard rules, and opportunistic (no-output) targets.
func newWalker(p *eval.Program, opts Options) *walker {
	if opts.Cache == nil {
		opts.Cache = NewCache()
	}
	w := &walker{
		prog:          p,
		opts:          opts,
		candidates:    map[string][]*eval.Target{},
		candCache:     map[string][]*eval.Target{},
		wildInstances: map[string]*eval.Target{},
		chosen:        map[string]*eval.Target{},
		chosenSet:     map[string]bool{},
		sat:           map[*eval.Target]bool{},
		satActive:     map[*eval.Target]bool{},
		memo:          map[*eval.Target]resolved{},
		resolving:     map[*eval.Target]bool{},
		done:          map[*eval.Target]bool{},
		arrayDone:     map[*ArrayGroup]bool{},
		active:        map[string]bool{},
		pullWhy:       map[*eval.Target]string{},
		plan:          &Plan{ArrayOf: map[*eval.Target]*ArrayGroup{}, Why: map[*eval.Target]string{}},
	}
	for _, t := range p.Targets {
		// A target with no outputs is opportunistic: it runs after the goals, only
		// if its inputs are already available, and never forces them to build.
		if len(t.Outputs) == 0 {
			if t.HasBody {
				w.opportunistic = append(w.opportunistic, t)
			}
			continue
		}
		wild := false
		for _, o := range t.Outputs {
			if strings.Contains(o, "%") {
				wild = true
			}
		}
		if wild {
			w.wildcards = append(w.wildcards, t)
			continue
		}
		// Keep every definition for an output, in source order: an output may have
		// more than one rule, and we pick the first whose inputs are satisfiable.
		for _, o := range t.Outputs {
			w.candidates[o] = append(w.candidates[o], t)
		}
	}
	return w
}

// Goals returns the goals a build starts from: the explicit goals, else the
// program's @default, else its first defined target (nil if none).
func Goals(p *eval.Program, goals []string) []string {
	if len(goals) > 0 {
		return goals
	}
	if len(p.Default) > 0 {
		return p.Default
	}
	if p.FirstOutput != "" {
		return []string{p.FirstOutput}
	}
	return nil
}

type resolved struct {
	willRun bool
	eff     int64
	effFrom string // the file eff is the mtime of (an input, when no output exists)
	why     string // when willRun: the first reason found
}

type walker struct {
	prog *eval.Program
	opts Options
	plan *Plan

	candidates    map[string][]*eval.Target // explicit rules per output, source order
	wildcards     []*eval.Target            // wildcard (%) rules
	opportunistic []*eval.Target            // no-output targets, run after the goals
	candCache     map[string][]*eval.Target // resolved candidate list per path (explicit + wildcard instances)
	wildInstances map[string]*eval.Target   // (rule,stem) -> instantiated target, shared across sibling outputs
	chosen        map[string]*eval.Target   // memoized chosen producer per path
	chosenSet     map[string]bool           // whether chosen[path] has been computed (nil is a valid choice)
	sat           map[*eval.Target]bool     // memoized satisfiability
	satActive     map[*eval.Target]bool     // satisfiability recursion guard

	memo      map[*eval.Target]resolved
	resolving map[*eval.Target]bool
	done      map[*eval.Target]bool // pulled into the plan (planned, or considered as an array member)

	arrayDone map[*ArrayGroup]bool    // group already planned
	active    map[string]bool         // memoized IsActive answers
	pullWhy   map[*eval.Target]string // why an up-to-date target is pulled anyway (temp look-through)
}

func (w *walker) emit(s Step) { w.plan.Steps = append(w.plan.Steps, s) }

// isActive reports whether a ledger job is still active, probing the scheduler
// at most once per job id (a job owning many outputs, or every task of a large
// array, would otherwise flood the scheduler with status calls).
func (w *walker) isActive(id string) bool {
	if w.opts.IsActive == nil {
		return true
	}
	if v, ok := w.active[id]; ok {
		return v
	}
	v := w.opts.IsActive(id)
	w.active[id] = v
	debug.Logf(3, "active? %s = %v", id, v)
	return v
}

// activeOwner reports the active ledger job that last produced output.
func (w *walker) activeOwner(output string) (string, bool) {
	if w.opts.Ledger == nil {
		return "", false
	}
	owner, ok, err := w.opts.Ledger.OwnerOf(output)
	if err != nil || !ok || owner == "" || !w.isActive(owner) {
		return "", false
	}
	return owner, true
}

// external reports an active ledger job (from a prior run or an earlier stage
// whose jobs are still queued) that will produce input.
func (w *walker) external(in string) (string, bool) {
	if p, ok := w.opts.Pending[in]; ok {
		debug.Logf(3, "external dep: %s pending from stage %s (job %q)", in, p.Stage, p.JobID)
		return p.JobID, true
	}
	owner, ok := w.activeOwner(in)
	if ok {
		debug.Logf(3, "external dep: %s owned by active job %s", in, owner)
	}
	return owner, ok
}

// reuseOwner reports an active ledger job that already owns one of t's outputs,
// so a restart depends on it instead of running t again. Every output is
// checked, not just the first: a target's outputs are produced by one job, but
// the first may be unowned while a later one is owned.
func (w *walker) reuseOwner(t *eval.Target) (string, bool) {
	for _, o := range t.Outputs {
		if owner, ok := w.activeOwner(o); ok {
			return owner, true
		}
	}
	return "", false
}

func (w *walker) buildGoal(goal string) error {
	t := w.producerFor(goal)
	if t == nil {
		if !w.statExists(goal) {
			return fmt.Errorf("no rule to make %q and it does not exist", goal)
		}
		debug.Logf(2, "goal %s: already present, nothing to build", goal)
		return nil
	}
	debug.Logf(2, "goal %s → %s", goal, Label(t))
	res, err := w.resolve(t)
	if err != nil {
		return err
	}
	if res.willRun {
		return w.pull(t)
	}
	return nil
}

// pull plans target t (after the prerequisites it needs). Array members are
// planned as a group (once). A bodyless aggregator pulls its prerequisites but
// is not itself a step.
func (w *walker) pull(t *eval.Target) error {
	if w.done[t] {
		return nil
	}
	if g := w.plan.ArrayOf[t]; g != nil {
		return w.pullArrayGroup(g)
	}
	w.done[t] = true

	deps, err := w.collectDeps(t)
	if err != nil {
		return err
	}
	if !t.HasBody {
		return nil // bodyless aggregator
	}
	w.plan.Why[t] = w.why(t)
	if owner, ok := w.reuseOwner(t); ok {
		debug.Logf(2, "reuse %s: owned by active job %s", Label(t), owner)
		w.emit(Step{Kind: Reuse, Target: t, JobID: owner})
		return nil
	}
	debug.Logf(3, "plan %s", Label(t))
	w.emit(Step{Kind: Job, Target: t, Deps: deps})
	return nil
}

// collectDeps resolves t's inputs into dependencies, pulling any in-build
// producers that must run (stale, or a missing temp output — temp look-through)
// and recording external (ledger) producers for inputs not on disk.
func (w *walker) collectDeps(t *eval.Target) ([]Dep, error) {
	var deps []Dep
	for _, in := range t.Inputs {
		pt := w.producerFor(in)
		if pt == nil {
			// No in-build producer: if it's not on disk but an external job (ledger)
			// will produce it, depend on that job.
			if !w.statExists(in) {
				if id, ok := w.external(in); ok && id != "" {
					deps = append(deps, Dep{JobID: id})
				}
			}
			continue
		}
		sub, err := w.resolve(pt)
		if err != nil {
			return nil, err
		}
		if sub.willRun || !w.statExists(in) {
			if !sub.willRun {
				if _, ok := w.pullWhy[pt]; !ok {
					w.pullWhy[pt] = fmt.Sprintf("temp output %s is missing and %s needs it", in, Label(t))
				}
			}
			if err := w.pull(pt); err != nil {
				return nil, err
			}
			deps = append(deps, Dep{Producer: pt})
		}
	}
	return deps, nil
}

// detectArrays groups targets that mark themselves with a job.array task index
// (from one declaration) so they can be submitted as one scheduler array.
func (w *walker) detectArrays() error {
	groups := map[token.Pos]*ArrayGroup{}
	for _, t := range w.prog.Targets {
		// Only real (bodied, output-producing) targets whose body even mentions
		// job.array are candidates — this keeps non-array pipelines free of the
		// extra per-target render below.
		if !t.HasBody || len(t.Outputs) == 0 || !strings.Contains(t.Body, "job.array") {
			continue
		}
		idx, ok, err := w.prog.ArrayIndex(t)
		if err != nil {
			return fmt.Errorf("%s: %w", Label(t), err)
		}
		if !ok {
			continue
		}
		g := groups[t.Pos]
		if g == nil {
			g = &ArrayGroup{Name: Label(t), Index: map[*eval.Target]int{}}
			groups[t.Pos] = g
		}
		for _, m := range g.Members {
			if g.Index[m] == idx {
				return fmt.Errorf("array %q: duplicate job.array index %d — each element's index must be unique", g.Name, idx)
			}
		}
		g.Members = append(g.Members, t)
		g.Index[t] = idx
		w.plan.ArrayOf[t] = g
	}
	return nil
}

// pullArrayGroup plans a whole array group at once: it pulls each member's
// prerequisites, then emits one Array step holding the members that must run.
// Up-to-date members are left out, so a restart submits only the gaps (sparse).
func (w *walker) pullArrayGroup(g *ArrayGroup) error {
	if w.arrayDone[g] {
		return nil
	}
	w.arrayDone[g] = true

	step := Step{Kind: Array, Group: g, MemberDeps: map[*eval.Target][]Dep{}, Reused: map[*eval.Target]string{}}
	for _, m := range g.Members {
		if w.done[m] {
			continue
		}
		w.done[m] = true
		deps, err := w.collectDeps(m)
		if err != nil {
			return err
		}
		res, err := w.resolve(m)
		if err != nil {
			return err
		}
		// Sparse: include a member when it is stale OR any of its outputs is missing
		// (temp outputs don't count toward willRun, but a downstream still needs them
		// built). Up-to-date members are skipped.
		if !m.HasBody || (!res.willRun && w.outputsPresent(m)) {
			continue
		}
		step.MemberDeps[m] = deps
		w.plan.Why[m] = w.why(m)
		if owner, ok := w.reuseOwner(m); ok {
			step.Reused[m] = owner
		}
		step.Members = append(step.Members, m)
		step.Indices = append(step.Indices, g.Index[m])
	}
	if len(step.Members) == 0 {
		return nil
	}
	debug.Logf(2, "array %s: %d/%d member(s) to submit (indices %v)", g.Name, len(step.Members), len(g.Members), step.Indices)
	w.emit(step)
	return nil
}

// why says why a target pulled into the plan runs: the reason it is stale, or,
// for an up-to-date target, the missing (temp) output a downstream needs.
func (w *walker) why(t *eval.Target) string {
	if res, ok := w.memo[t]; ok && res.willRun {
		return res.why
	}
	if r, ok := w.pullWhy[t]; ok {
		return r
	}
	for _, o := range t.Outputs {
		if !w.statExists(o) {
			return fmt.Sprintf("temp output %s is missing", o)
		}
	}
	return ""
}

// outputsPresent reports whether every one of t's outputs is on disk.
func (w *walker) outputsPresent(t *eval.Target) bool {
	for _, o := range t.Outputs {
		if !w.statExists(o) {
			return false
		}
	}
	return true
}

func (w *walker) resolve(t *eval.Target) (resolved, error) {
	if res, ok := w.memo[t]; ok {
		return res, nil
	}
	if w.resolving[t] {
		return resolved{}, fmt.Errorf("dependency cycle involving %v", t.Outputs)
	}
	w.resolving[t] = true
	defer delete(w.resolving, t)

	var inNewest int64
	newestIn := ""   // the input with mtime inNewest, as shown in a reason
	newestFile := "" // the file behind it (differs through a missing temp output)
	anyInputRebuilt := false
	why := "" // the first reason t must run
	for _, in := range t.Inputs {
		if pt := w.producerFor(in); pt != nil {
			sub, err := w.resolve(pt)
			if err != nil {
				return resolved{}, err
			}
			if sub.willRun {
				if !anyInputRebuilt {
					if owner, ok := w.reuseOwner(pt); ok {
						why = fmt.Sprintf("input %s is still being built by active job %s", in, owner)
					} else {
						why = fmt.Sprintf("input %s will be rebuilt", in)
					}
				}
				anyInputRebuilt = true
			} else if sub.eff > inNewest {
				inNewest, newestIn, newestFile = sub.eff, in, in
				if sub.effFrom != "" && sub.effFrom != in {
					// in is a missing temp output: its mtime stands in for its inputs'
					newestIn = fmt.Sprintf("%s (through temp %s)", sub.effFrom, in)
					newestFile = sub.effFrom
				}
			}
			continue
		}
		m, ok := w.statMtime(in)
		if !ok {
			// Not on disk and no in-build producer: maybe a prior run / earlier stage
			// will produce it (tracked in the ledger). Treat it as a rebuilt input.
			if owner, ext := w.external(in); ext {
				if !anyInputRebuilt {
					if p, ok := w.opts.Pending[in]; ok {
						why = fmt.Sprintf("input %s will be produced by stage %s", in, p.Stage)
						if p.JobID != "" {
							why += " (job " + p.JobID + ")"
						}
					} else {
						why = fmt.Sprintf("input %s is not built yet (owned by active job %s)", in, owner)
					}
				}
				anyInputRebuilt = true
				continue
			}
			return resolved{}, fmt.Errorf("no rule to make %q (needed by %v)", in, t.Outputs)
		}
		if m > inNewest {
			inNewest, newestIn, newestFile = m, in, in
		}
	}

	// -force rebuilds every target in the goal graph regardless of mtime/existence.
	willRun := anyInputRebuilt || w.opts.Force
	if !anyInputRebuilt && w.opts.Force {
		why = "forced (-force)"
	}
	if !willRun {
		for _, o := range t.Outputs {
			if !t.Temp[o] && !w.statExists(o) {
				willRun = true
				why = fmt.Sprintf("output %s is missing", o)
				break
			}
		}
	}
	// -ignore-mtime / cgp.ignore_mtime: existence-only staleness, so an existing
	// output is never stale just because an input is newer.
	if !willRun && !w.opts.IgnoreMtime {
		for _, o := range t.Outputs {
			if m, ok := w.statMtime(o); ok && m < inNewest {
				willRun = true
				why = fmt.Sprintf("input %s is newer than output %s", newestIn, o)
				break
			}
		}
	}

	if debug.On(2) {
		debug.Logf(2, "resolve %s: willRun=%v (inputs-rebuilt=%v force=%v ignore-mtime=%v)", Label(t), willRun, anyInputRebuilt, w.opts.Force, w.opts.IgnoreMtime)
	}
	res := resolved{willRun: willRun}
	if willRun {
		res.why = why
	}
	if !willRun {
		minOut := int64(math.MaxInt64)
		minFrom := ""
		for _, o := range t.Outputs {
			if m, ok := w.statMtime(o); ok {
				if m < minOut {
					minOut, minFrom = m, o
				}
			}
		}
		if minFrom != "" {
			res.eff, res.effFrom = minOut, minFrom
		} else {
			res.eff, res.effFrom = inNewest, newestFile
		}
	}
	w.memo[t] = res
	return res, nil
}

// producerFor returns the rule chosen to build path: the first candidate (in
// source order, explicit rules before wildcards) whose inputs are all
// satisfiable. If none is satisfiable it falls back to the first candidate so
// the eventual "no rule to make" error points somewhere sensible; nil only when
// there is no candidate at all. The choice is memoized so every query agrees on
// the same producer.
func (w *walker) producerFor(path string) *eval.Target {
	if w.chosenSet[path] {
		return w.chosen[path]
	}
	cands := w.candidatesFor(path)
	var pick *eval.Target
	for _, c := range cands {
		if w.satisfiable(c) {
			pick = c
			break
		}
	}
	if pick == nil && len(cands) > 0 {
		pick = cands[0]
	}
	w.chosen[path] = pick
	w.chosenSet[path] = true
	return pick
}

// candidatesFor returns every rule that can produce path: the explicit
// definitions (source order) followed by matching wildcard instantiations. A
// wildcard instance is created once per (rule, stem) and shared, so sibling
// outputs of a multi-output wildcard resolve to the same target.
func (w *walker) candidatesFor(path string) []*eval.Target {
	if c, ok := w.candCache[path]; ok {
		return c
	}
	c := append([]*eval.Target{}, w.candidates[path]...)
	for _, rule := range w.wildcards {
		if stem, ok := matchWildcard(rule, path); ok {
			key := fmt.Sprintf("%p\x00%s", rule, stem)
			inst, ok := w.wildInstances[key]
			if !ok {
				inst = instantiate(rule, stem)
				w.wildInstances[key] = inst
			}
			c = append(c, inst)
		}
	}
	w.candCache[path] = c
	return c
}

// satisfiable reports whether every input of t can be provided — on disk, by a
// satisfiable producer (recursively), or by an external (ledger) job. A
// dependency cycle is treated as unsatisfiable.
func (w *walker) satisfiable(t *eval.Target) bool {
	if v, ok := w.sat[t]; ok {
		return v
	}
	if w.satActive[t] {
		return false
	}
	w.satActive[t] = true
	ok := true
	for _, in := range t.Inputs {
		if !w.inputSatisfiable(in) {
			ok = false
			break
		}
	}
	delete(w.satActive, t)
	w.sat[t] = ok
	return ok
}

func (w *walker) inputSatisfiable(in string) bool {
	if w.statExists(in) {
		return true
	}
	for _, c := range w.candidatesFor(in) {
		if w.satisfiable(c) {
			return true
		}
	}
	if _, ext := w.external(in); ext {
		return true
	}
	return false
}

// opportunisticReady reports whether all of an opportunistic target's inputs are
// already available (without building anything).
func (w *walker) opportunisticReady(t *eval.Target) bool {
	for _, in := range t.Inputs {
		if !w.available(in) {
			return false
		}
	}
	return true
}

// available reports whether input is on disk, is produced by a job planned this
// build, or is owned by an external (ledger) job.
func (w *walker) available(in string) bool {
	if w.statExists(in) {
		return true
	}
	if pt := w.producerFor(in); pt != nil && w.done[pt] {
		return true
	}
	if _, ext := w.external(in); ext {
		return true
	}
	return false
}

// opportunisticDeps: an opportunistic target depends on the in-build producers
// of its inputs (or the external jobs owning inputs not on disk), so a scheduler
// runs it last.
func (w *walker) opportunisticDeps(t *eval.Target) []Dep {
	var deps []Dep
	for _, in := range t.Inputs {
		if pt := w.producerFor(in); pt != nil {
			deps = append(deps, Dep{Producer: pt})
		} else if !w.statExists(in) {
			if id, ok := w.external(in); ok && id != "" {
				deps = append(deps, Dep{JobID: id})
			}
		}
	}
	return deps
}

// matchWildcard reports whether rule's `%` pattern matches goal, returning the
// stem.
func matchWildcard(rule *eval.Target, goal string) (string, bool) {
	for _, p := range rule.Outputs {
		i := strings.IndexByte(p, '%')
		if i < 0 {
			continue
		}
		prefix, suffix := p[:i], p[i+1:]
		if len(goal) > len(prefix)+len(suffix) &&
			strings.HasPrefix(goal, prefix) && strings.HasSuffix(goal, suffix) {
			return goal[len(prefix) : len(goal)-len(suffix)], true
		}
	}
	return "", false
}

// instantiate concretizes a wildcard rule for the given stem (substituting `%`
// in its outputs and inputs).
func instantiate(rule *eval.Target, stem string) *eval.Target {
	inst := &eval.Target{
		Special: rule.Special,
		Body:    rule.Body,
		HasBody: rule.HasBody,
		Stem:    stem,
		Scope:   rule.Scope,
		Temp:    map[string]bool{},
	}
	for _, o := range rule.Outputs {
		ro := strings.ReplaceAll(o, "%", stem)
		inst.Outputs = append(inst.Outputs, ro)
		inst.Temp[ro] = rule.Temp[o]
	}
	for _, in := range rule.Inputs {
		inst.Inputs = append(inst.Inputs, strings.ReplaceAll(in, "%", stem))
	}
	return inst
}

// Label is a human-readable name for a target (its outputs, or its special name).
func Label(t *eval.Target) string {
	if t.Special != "" {
		return "@" + t.Special
	}
	if len(t.Outputs) > 0 {
		return strings.Join(t.Outputs, " ")
	}
	return "(opportunistic)"
}

func (w *walker) path(p string) string {
	if w.opts.Dir == "" || strings.HasPrefix(p, "/") {
		return p
	}
	return w.opts.Dir + "/" + p
}

func (w *walker) statExists(p string) bool { return w.opts.Cache.stat(w.path(p)).exists }

func (w *walker) statMtime(p string) (int64, bool) {
	s := w.opts.Cache.stat(w.path(p))
	return s.mtime, s.exists
}
