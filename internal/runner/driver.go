package runner

import (
	"fmt"

	"github.com/compgenlab/cgpipe/internal/debug"
	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/plan"
)

// arrayBackend is an optional Backend capability: submit a group of array-member
// targets as one scheduler job array, returning each member's per-task job id and
// the array's base id (for downstream whole-array dependencies). deps are shared
// afterok ids; aftercorr carries element-wise array→array partner ids. A backend
// that doesn't implement it (shell, …) falls back to submitting each member
// individually.
type arrayBackend interface {
	SubmitArray(members []*eval.Target, indices []int, deps, aftercorr []string) (ids map[*eval.Target]string, baseID string, err error)
}

// Backend runs or submits a single target. deps are the job ids of upstream
// targets that ran/submitted in this build (for wiring scheduler dependencies);
// the returned id identifies this job ("" if the backend has none, e.g. the
// local shell). Submit is only called for targets that must run and have a body.
type Backend interface {
	Submit(t *eval.Target, deps []string) (jobID string, err error)
	// PostSubmit runs the @postsubmit hook (if any) on the submit host, once for
	// the job just submitted, with its id available as ${jobid}.
	PostSubmit(job *eval.Target, jobID string) error
}

// reuseReporter is an optional Backend capability: be told that the plan reused
// an active ledger job for t instead of running it (e.g. to print a note). The
// decision is the plan's; the backend only reports it.
type reuseReporter interface {
	Reused(t *eval.Target, jobID string)
}

// Options configure a build.
type Options struct {
	Goals []string    // explicit targets; empty => program default / first target
	Dir   string      // working directory for file-existence / mtime checks
	Cache *plan.Cache // shared stat cache (created per-build if nil)
	Force bool        // rebuild every target in the goal graph regardless of staleness
	// IgnoreMtime decides staleness by existence only: skip the
	// output-older-than-input check (missing outputs and rebuilt upstreams still
	// trigger a run).
	IgnoreMtime bool
	// Ledger and IsActive let the plan depend on, or reuse, still-active jobs
	// from a prior run / earlier stage (see plan.Options).
	Ledger   plan.Ledger
	IsActive func(jobID string) bool
	// Pending: outputs an earlier workflow stage will produce (see plan.Options).
	Pending map[string]plan.Pending
	// Produced, when non-nil, is filled with every output of a job this build
	// ran, submitted or reused, mapped to its job id ("" when the backend has
	// none) — so a workflow can hand it to later stages as Pending.
	Produced map[string]string
}

// Build plans the program's goals and executes the plan on the backend.
func Build(p *eval.Program, b Backend, opts Options) error {
	pl, err := plan.Build(p, plan.Options{
		Goals: opts.Goals, Dir: opts.Dir, Cache: opts.Cache,
		Force: opts.Force, IgnoreMtime: opts.IgnoreMtime,
		Ledger: opts.Ledger, IsActive: opts.IsActive, Pending: opts.Pending,
	})
	if err != nil {
		return err
	}
	return Execute(p, pl, b, opts.Produced)
}

// Execute runs a plan's steps on the backend in order. When produced is
// non-nil, it is filled with each output of a job that ran (or was reused) →
// that job's id.
func Execute(p *eval.Program, pl *plan.Plan, b Backend, produced map[string]string) error {
	x := &executor{
		prog:       p,
		plan:       pl,
		backend:    b,
		jobID:      map[*eval.Target]string{},
		arrayTask:  map[*eval.Target]string{},
		reusedTask: map[*eval.Target]bool{},
	}
	for _, s := range pl.Steps {
		var err error
		switch s.Kind {
		case plan.Job:
			err = x.runJob(s)
		case plan.Array:
			err = x.runArray(s)
		case plan.Opportunistic:
			_, err = x.doSubmit(s.Target, x.ids(s.Deps))
		case plan.Special:
			_, err = x.doSubmit(s.Target, nil)
		case plan.Reuse:
			err = x.runReuse(s)
		}
		if err != nil {
			return err
		}
	}
	if produced != nil {
		for t := range pl.Why { // every target planned to run or be reused
			for _, o := range t.Outputs {
				produced[o] = x.jobID[t]
			}
		}
	}
	return nil
}

type executor struct {
	prog    *eval.Program
	plan    *plan.Plan
	backend Backend

	jobID      map[*eval.Target]string // job id per target run/submitted so far
	arrayTask  map[*eval.Target]string // array member → base id of the scheduler array it was submitted in
	reusedTask map[*eval.Target]bool   // array member reused from the ledger (not submitted this run)
}

// depEdge is a resolved dependency of a target: the wired job id and, for an
// in-build producer, the target that produced it (nil for external/ledger deps).
// The producer lets the executor recognize array-group structure (to collapse a
// whole-array dependency to its base id, or detect element-wise aftercorr edges).
type depEdge struct {
	id       string
	producer *eval.Target
}

// edges resolves a step's dependencies to job ids. An in-build producer that
// returned no id (a bodyless aggregator, the local shell, a skipped array
// member) contributes no edge.
func (x *executor) edges(deps []plan.Dep) []depEdge {
	var out []depEdge
	for _, d := range deps {
		if d.Producer == nil {
			out = append(out, depEdge{id: d.JobID})
			continue
		}
		if id := x.jobID[d.Producer]; id != "" {
			out = append(out, depEdge{id: id, producer: d.Producer})
		}
	}
	return out
}

// ids resolves dependencies to a plain job-id list (no array collapsing).
func (x *executor) ids(deps []plan.Dep) []string {
	var ids []string
	for _, e := range x.edges(deps) {
		ids = append(ids, e.id)
	}
	return ids
}

func (x *executor) runJob(s plan.Step) error {
	deps := x.collapseFullArrayDeps(x.edges(s.Deps))
	debug.Logf(3, "submit %s deps=%v", plan.Label(s.Target), deps)
	id, err := x.doSubmit(s.Target, deps)
	if err != nil {
		return err
	}
	x.jobID[s.Target] = id
	return nil
}

// runReuse records a reused ledger job as s.Target's job id, so downstream jobs
// depend on it. Nothing is submitted, so @postsubmit does not run.
func (x *executor) runReuse(s plan.Step) error {
	x.reused(s.Target, s.JobID)
	x.jobID[s.Target] = s.JobID
	return nil
}

func (x *executor) reused(t *eval.Target, id string) {
	if rr, ok := x.backend.(reuseReporter); ok {
		rr.Reused(t, id)
	}
}

// collapseFullArrayDeps turns dependency edges into the job-id list to wire. When
// a consumer depends on *every* member of one array group, the per-task ids of
// the members submitted together in one scheduler array are replaced with that
// array's base id — one compact directive (e.g. afterok:<arrayid>) instead of N
// task addresses, which schedulers expand back to the same per-task edges. A
// base id covers only the tasks submitted under it: members reused from the
// ledger (tasks of an earlier array) keep their own ids, and a group split
// across several submissions contributes one base id per submission.
func (x *executor) collapseFullArrayDeps(edges []depEdge) []string {
	seen := map[*plan.ArrayGroup]map[*eval.Target]bool{}
	for _, e := range edges {
		if e.producer == nil {
			continue
		}
		if g := x.plan.ArrayOf[e.producer]; g != nil {
			if seen[g] == nil {
				seen[g] = map[*eval.Target]bool{}
			}
			seen[g][e.producer] = true
		}
	}
	var ids []string
	added := map[string]bool{}
	for _, e := range edges {
		if e.producer != nil {
			g := x.plan.ArrayOf[e.producer]
			if base := x.arrayTask[e.producer]; base != "" && g != nil && len(seen[g]) == len(g.Members) {
				if !added[base] {
					ids = append(ids, base)
					added[base] = true
				}
				continue
			}
		}
		ids = append(ids, e.id)
	}
	return ids
}

// arrayBatch is one submission of (part of) an array group: the members, and
// the afterok / aftercorr ids they share.
type arrayBatch struct {
	members   []*eval.Target
	deps      []string
	aftercorr []string
}

// runArray submits an array step. Members the plan reused from the ledger keep
// their existing job id and are not submitted. The rest are handed to the
// backend as one array per batch (arrayBatches) — normally one, but an
// element-wise dependency on a partly reused upstream array needs more.
func (x *executor) runArray(s plan.Step) error {
	g := s.Group
	ids := map[*eval.Target]string{}
	index := map[*eval.Target]int{}
	var submit []*eval.Target
	for i, m := range s.Members {
		if owner, ok := s.Reused[m]; ok {
			x.reused(m, owner)
			ids[m] = owner
			x.reusedTask[m] = true
			continue
		}
		submit = append(submit, m)
		index[m] = s.Indices[i]
	}
	edges := map[*eval.Target][]depEdge{}
	for _, m := range submit {
		edges[m] = x.edges(s.MemberDeps[m])
	}
	batches, err := x.arrayBatches(g, submit, edges)
	if err != nil {
		return err
	}

	for _, bt := range batches {
		if ab, ok := x.backend.(arrayBackend); ok {
			var indices []int
			for _, m := range bt.members {
				indices = append(indices, index[m])
			}
			got, base, err := ab.SubmitArray(bt.members, indices, bt.deps, bt.aftercorr)
			if err != nil {
				return err
			}
			for m, id := range got {
				ids[m] = id
			}
			if base != "" {
				for _, m := range bt.members {
					x.arrayTask[m] = base
				}
			}
		} else {
			// Backend without array support (shell, …): one submit per member.
			if len(bt.aftercorr) > 0 {
				return fmt.Errorf("array %q: element-wise (aftercorr) dependencies need an array-capable scheduler", g.Name)
			}
			for _, m := range bt.members {
				id, err := x.backend.Submit(m, bt.deps)
				if err != nil {
					return err
				}
				ids[m] = id
			}
		}
	}
	for _, m := range s.Members {
		x.jobID[m] = ids[m]
	}
	// @postsubmit runs only for the members actually submitted, not reused ones.
	for _, m := range submit {
		if err := x.postSubmit(m, ids[m]); err != nil {
			return err
		}
	}
	return nil
}

// arrayBatches splits the members of g to submit into submissions, each with its
// dependency directives.
//
// The common case is one submission with a single shared afterok set
// (scatter/gather), which every member must agree on.
//
// An element-wise array→array edge — each member m (index i) depending only on
// partner group A's task i — becomes an aftercorr:<base> directive on A's array,
// with any remaining shared deps as afterok. aftercorr pairs task i with task i
// of the array named by <base>, so members are batched by the submission their
// partner task belongs to. Members whose partner was reused from the ledger
// (a task of an earlier array) can't be paired that way; they form one batch
// with afterok on all of their partners' ids (each waits on every reused
// partner — longer than strictly needed, never too short).
func (x *executor) arrayBatches(g *plan.ArrayGroup, submit []*eval.Target, edges map[*eval.Target][]depEdge) ([]arrayBatch, error) {
	if len(submit) == 0 {
		return nil, nil
	}
	// elemEdge finds m's edge to an array partner (≠ g) at m's own index — the
	// signature of an element-wise dependency. It must be the *only* edge into that
	// partner: a member depending on every task of an upstream array is a broadcast
	// (a whole-array afterok), not element-wise. Returns the partner group and the
	// edge's position in m's slice (-1 if none).
	elemEdge := func(m *eval.Target) (*plan.ArrayGroup, int) {
		i := g.Index[m]
		perGroup := map[*plan.ArrayGroup]int{}
		for _, e := range edges[m] {
			if e.producer == nil {
				continue
			}
			if a := x.plan.ArrayOf[e.producer]; a != nil && a != g {
				perGroup[a]++
			}
		}
		for k, e := range edges[m] {
			if e.producer == nil {
				continue
			}
			a := x.plan.ArrayOf[e.producer]
			if a != nil && a != g && a.Index[e.producer] == i && perGroup[a] == 1 {
				return a, k
			}
		}
		return nil, -1
	}

	// A partner group must be element-wise for *every* member, and the same group.
	var partner *plan.ArrayGroup
	allElem := true
	for _, m := range submit {
		a, _ := elemEdge(m)
		if a == nil {
			allElem = false
			break
		}
		if partner == nil {
			partner = a
		} else if partner != a {
			return nil, fmt.Errorf("array %q: element-wise dependencies on more than one array are not supported", g.Name)
		}
	}

	if allElem && partner != nil {
		// Batch by the partner task's submission: its array's base id, or "" for a
		// partner reused from the ledger. A partner submitted in this run but not
		// as a scheduler array (one job per element) has no base to pair with.
		var batches []*arrayBatch
		byBase := map[string]*arrayBatch{}
		partnerIDs := map[*arrayBatch][]string{} // reused partners, for the "" batch
		for _, m := range submit {
			_, k := elemEdge(m)
			pe := edges[m][k]
			base := x.arrayTask[pe.producer]
			if base == "" && !x.reusedTask[pe.producer] {
				return nil, fmt.Errorf("array %q: aftercorr partner %q was not submitted as a scheduler array", g.Name, partner.Name)
			}
			rem := make([]depEdge, 0, len(edges[m]))
			rem = append(rem, edges[m][:k]...)
			rem = append(rem, edges[m][k+1:]...)
			shared := x.collapseFullArrayDeps(rem)

			bt := byBase[base]
			if bt == nil {
				bt = &arrayBatch{deps: shared}
				if base != "" {
					bt.aftercorr = []string{base}
				}
				byBase[base] = bt
				batches = append(batches, bt)
			} else if !sameDeps(bt.deps, shared) {
				return nil, fmt.Errorf("array %q: aftercorr members have differing non-element-wise dependencies", g.Name)
			}
			bt.members = append(bt.members, m)
			if base == "" {
				partnerIDs[bt] = append(partnerIDs[bt], pe.id)
			}
		}
		out := make([]arrayBatch, 0, len(batches))
		for _, bt := range batches {
			b := *bt
			b.deps = append(append([]string(nil), b.deps...), partnerIDs[bt]...)
			out = append(out, b)
		}
		return out, nil
	}

	// No element-wise pattern: one array submission carries one afterok directive,
	// so every member must resolve to the same dependency set.
	var deps []string
	for i, m := range submit {
		ids := x.collapseFullArrayDeps(edges[m])
		if i == 0 {
			deps = ids
		} else if !sameDeps(deps, ids) {
			return nil, fmt.Errorf("array %q has per-element dependencies (an element-wise array→array edge); "+
				"that needs aftercorr with matching index sets, or submit one job per target (drop job.array on one rule)", g.Name)
		}
	}
	return []arrayBatch{{members: submit, deps: deps}}, nil
}

// sameDeps reports whether two dependency-id lists are equal as sets.
func sameDeps(a, b []string) bool {
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, x := range a {
		sa[x] = true
	}
	for _, x := range b {
		sb[x] = true
	}
	if len(sa) != len(sb) {
		return false
	}
	for k := range sa {
		if !sb[k] {
			return false
		}
	}
	return true
}

// doSubmit submits a target and then runs the @postsubmit hook (once per
// submitted job, on the submit host) with the job's id.
func (x *executor) doSubmit(t *eval.Target, deps []string) (string, error) {
	id, err := x.backend.Submit(t, deps)
	if err != nil {
		return "", err
	}
	return id, x.postSubmit(t, id)
}

// postSubmit runs the @postsubmit hook (if the program has one) for job id.
func (x *executor) postSubmit(t *eval.Target, id string) error {
	if x.prog.Postsubmit != nil && x.prog.Postsubmit.HasBody {
		return x.backend.PostSubmit(t, id)
	}
	return nil
}
