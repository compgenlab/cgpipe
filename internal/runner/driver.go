// Package runner executes a plan: it hands each step of a plan.Plan to a
// Backend to run or submit, in order, threading the returned job ids as
// dependencies. Deciding *what* runs (goals, rule choice, staleness, arrays) is
// the plan package's job; the shell runner and the scheduler (template) runners
// are Backends over this shared executor.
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
	// ExternalDep reports a job (from a prior run / earlier stage, via the ledger)
	// that will produce input — used when input has no in-run producer and isn't on
	// disk yet. Returns ("", false) when there is none (e.g. the shell backend).
	ExternalDep(input string) (jobID string, ok bool)
	// PostSubmit runs the @postsubmit hook (if any) on the submit host, once for
	// the job just submitted, with its id available as ${jobid}.
	PostSubmit(job *eval.Target, jobID string) error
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
}

// Build plans the program's goals and executes the plan on the backend.
func Build(p *eval.Program, b Backend, opts Options) error {
	pl, err := plan.Build(p, plan.Options{
		Goals: opts.Goals, Dir: opts.Dir, Cache: opts.Cache,
		Force: opts.Force, IgnoreMtime: opts.IgnoreMtime,
		External: b.ExternalDep,
	})
	if err != nil {
		return err
	}
	return Execute(p, pl, b)
}

// Execute runs a plan's steps on the backend in order.
func Execute(p *eval.Program, pl *plan.Plan, b Backend) error {
	x := &executor{
		prog:      p,
		plan:      pl,
		backend:   b,
		jobID:     map[*eval.Target]string{},
		arrayBase: map[*plan.ArrayGroup]string{},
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
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type executor struct {
	prog    *eval.Program
	plan    *plan.Plan
	backend Backend

	jobID     map[*eval.Target]string     // job id per target run/submitted so far
	arrayBase map[*plan.ArrayGroup]string // group → base array job id (when submitted as one array)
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

// collapseFullArrayDeps turns dependency edges into the job-id list to wire. When
// a consumer depends on a per-task id of *every* member of one array group (and
// that group was submitted as a real scheduler array, so its base id is known),
// the per-task ids are replaced with the array's single base id — one compact
// directive (e.g. afterok:<arrayid>) instead of N task addresses, which schedulers
// expand back to the same per-task edges.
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
	full := map[*plan.ArrayGroup]bool{}
	for g, members := range seen {
		if x.arrayBase[g] != "" && len(members) == len(g.Members) {
			full[g] = true
		}
	}
	var ids []string
	added := map[*plan.ArrayGroup]bool{}
	for _, e := range edges {
		if e.producer != nil {
			if g := x.plan.ArrayOf[e.producer]; full[g] {
				if !added[g] {
					ids = append(ids, x.arrayBase[g])
					added[g] = true
				}
				continue
			}
		}
		ids = append(ids, e.id)
	}
	return ids
}

// runArray submits an array step: it derives the shared afterok deps and any
// element-wise aftercorr directive (arrayDepDirectives), then hands the members
// to the backend as one array.
func (x *executor) runArray(s plan.Step) error {
	g := s.Group
	edges := map[*eval.Target][]depEdge{}
	for _, m := range s.Members {
		edges[m] = x.edges(s.MemberDeps[m])
	}
	deps, aftercorr, err := x.arrayDepDirectives(g, s.Members, edges)
	if err != nil {
		return err
	}

	ids := map[*eval.Target]string{}
	if ab, ok := x.backend.(arrayBackend); ok {
		got, base, err := ab.SubmitArray(s.Members, s.Indices, deps, aftercorr)
		if err != nil {
			return err
		}
		ids = got
		if base != "" {
			x.arrayBase[g] = base
		}
	} else {
		// Backend without array support (shell, …): one submit per member.
		if len(aftercorr) > 0 {
			return fmt.Errorf("array %q: element-wise (aftercorr) dependencies need an array-capable scheduler", g.Name)
		}
		for _, m := range s.Members {
			id, err := x.backend.Submit(m, deps)
			if err != nil {
				return err
			}
			ids[m] = id
		}
	}
	for _, m := range s.Members {
		x.jobID[m] = ids[m]
		if x.prog.Postsubmit != nil && x.prog.Postsubmit.HasBody {
			if err := x.backend.PostSubmit(m, ids[m]); err != nil {
				return err
			}
		}
	}
	return nil
}

// arrayDepDirectives derives the dependency directives for an array group's stale
// members. The common case is a single shared afterok set (scatter/gather), which
// every member must agree on. An element-wise array→array edge — each member m
// (index i) depending only on partner group A's task i — instead becomes one
// aftercorr:<A> directive, with any remaining shared deps returned as afterok.
func (x *executor) arrayDepDirectives(g *plan.ArrayGroup, stale []*eval.Target, edges map[*eval.Target][]depEdge) (deps []string, aftercorr []string, err error) {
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
	for _, m := range stale {
		a, _ := elemEdge(m)
		if a == nil {
			allElem = false
			break
		}
		if partner == nil {
			partner = a
		} else if partner != a {
			return nil, nil, fmt.Errorf("array %q: element-wise dependencies on more than one array are not supported", g.Name)
		}
	}

	if allElem && partner != nil {
		// Partner must cover every member's index, and must have been submitted as a
		// real array (so it has a base id to wire the single aftercorr directive).
		base := x.arrayBase[partner]
		if base == "" {
			return nil, nil, fmt.Errorf("array %q: aftercorr partner %q was not submitted as a scheduler array", g.Name, partner.Name)
		}
		partnerIdx := map[int]bool{}
		for _, pm := range partner.Members {
			partnerIdx[partner.Index[pm]] = true
		}
		// The remaining (non-element-wise) deps must be identical across members.
		have := false
		for _, m := range stale {
			if !partnerIdx[g.Index[m]] {
				return nil, nil, fmt.Errorf("array %q: aftercorr partner %q has no task at index %d", g.Name, partner.Name, g.Index[m])
			}
			_, k := elemEdge(m)
			rem := make([]depEdge, 0, len(edges[m]))
			rem = append(rem, edges[m][:k]...)
			rem = append(rem, edges[m][k+1:]...)
			ids := x.collapseFullArrayDeps(rem)
			if !have {
				deps, have = ids, true
			} else if !sameDeps(deps, ids) {
				return nil, nil, fmt.Errorf("array %q: aftercorr members have differing non-element-wise dependencies", g.Name)
			}
		}
		return deps, []string{base}, nil
	}

	// No element-wise pattern: one array submission carries one afterok directive,
	// so every stale member must resolve to the same dependency set.
	have := false
	for _, m := range stale {
		ids := x.collapseFullArrayDeps(edges[m])
		if !have {
			deps, have = ids, true
		} else if !sameDeps(deps, ids) {
			return nil, nil, fmt.Errorf("array %q has per-element dependencies (an element-wise array→array edge); "+
				"that needs aftercorr with matching index sets, or submit one job per target (drop job.array on one rule)", g.Name)
		}
	}
	return deps, nil, nil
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
	if x.prog.Postsubmit != nil && x.prog.Postsubmit.HasBody {
		if err := x.backend.PostSubmit(t, id); err != nil {
			return "", err
		}
	}
	return id, nil
}
