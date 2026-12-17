package main

import (
	"fmt"
	"os"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/ledger"
	"github.com/compgenlab/cgpipe/internal/plan"
	"github.com/compgenlab/cgpipe/internal/runner/sched"
)

// explainer runs -explain: it plans a pipeline exactly as a real run would and
// prints the plan, without running or submitting anything.
//
// With a scheduler runner and cgp.ledger, the plan consults the ledger
// (read-only) and the scheduler's liveness check, as a real run does, so the
// explanation shows inputs owned by still-active jobs and jobs that would be
// reused. The shell runner makes no ledger lookups, so neither does its
// explanation.
//
// A workflow explains each stage in turn. Nothing actually runs, so a later
// stage would find an earlier stage's outputs missing; the outputs earlier
// stages would produce are therefore passed on (pending) and treated like
// outputs of an active job, just as a real scheduler run finds them owned by
// the earlier stage's queued jobs.
type explainer struct {
	stage   string            // current stage name ("" outside a workflow)
	pending map[string]string // output → "stage:<name>" of an earlier stage that would produce it
}

func (x *explainer) run(prog *eval.Program, runnerName string, opts plan.Options) int {
	var lg plan.Ledger
	var isActive func(string) bool
	if sch, ok := sched.For(runnerName); ok {
		if v, ok := prog.Get("cgp.ledger"); ok && eval.Stringify(v) != "" {
			l, err := ledger.OpenRead(eval.Stringify(v))
			if err != nil {
				fmt.Fprintf(os.Stderr, "cgp: ledger: %v\n", err)
				return 1
			}
			defer l.Close()
			lg, isActive = l, sch.IsActive
		}
	} else if runnerName != "shell" && runnerName != "graphviz" && runnerName != "html" {
		fmt.Fprintf(os.Stderr, "cgp: unknown runner %q\n", runnerName)
		return 2
	}
	if len(x.pending) > 0 {
		lg, isActive = pendingLedger{x.pending, lg}, pendingActive(x.pending, isActive)
	}
	opts.Ledger, opts.IsActive = lg, isActive

	pl, err := plan.Build(prog, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	if err := plan.Explain(os.Stdout, pl); err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	if x.stage != "" {
		for t := range pl.Why {
			for _, o := range t.Outputs {
				x.pending[o] = "stage:" + x.stage
			}
		}
	}
	return 0
}

// pendingLedger answers OwnerOf for the outputs earlier stages would produce,
// and defers to the real ledger (if any) for everything else.
type pendingLedger struct {
	pending map[string]string
	next    plan.Ledger
}

func (l pendingLedger) OwnerOf(out string) (string, bool, error) {
	if id, ok := l.pending[out]; ok {
		return id, true, nil
	}
	if l.next == nil {
		return "", false, nil
	}
	return l.next.OwnerOf(out)
}

// pendingActive reports the earlier stages' pseudo-jobs as active, and asks the
// scheduler (nil: every owner is active) about real job ids.
func pendingActive(pending map[string]string, next func(string) bool) func(string) bool {
	stages := map[string]bool{}
	for _, id := range pending {
		stages[id] = true
	}
	return func(id string) bool {
		if stages[id] {
			return true
		}
		return next == nil || next(id)
	}
}
