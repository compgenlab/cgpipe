package main

import (
	"fmt"
	"os"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/ledger"
	"github.com/compgenlab/cgpipe/internal/plan"
	"github.com/compgenlab/cgpipe/internal/runner/sched"
)

// stageLink carries what one workflow stage hands the stages after it. Each
// stage is planned on its own, so a later stage only knows an earlier stage's
// outputs are coming through pending: under -dr, -explain, the shell runner
// (which emits a script rather than running it) or a scheduler run without a
// ledger, those outputs don't exist yet when the later stage is planned.
type stageLink struct {
	pending  map[string]plan.Pending // outputs of earlier stages → stage and job id
	produced map[string]string       // filled by the current stage: output → job id
	drySeq   int                     // dry-run job id counter shared by the stages
}

// runExplain runs -explain: it plans a pipeline exactly as a real run would and
// prints the plan, without running or submitting anything.
//
// With a scheduler runner and cgp.ledger, the plan consults the ledger
// (read-only) and the scheduler's liveness check, as a real run does, so the
// explanation shows inputs owned by still-active jobs and jobs that would be
// reused. The shell runner makes no ledger lookups, so neither does its
// explanation. In a workflow, produced (non-nil) is filled with the outputs the
// stage would produce, so later stages see them as coming.
func runExplain(prog *eval.Program, runnerName string, opts plan.Options, produced map[string]string) int {
	if sch, ok := sched.For(runnerName); ok {
		if v, ok := prog.Get("cgp.ledger"); ok && eval.Stringify(v) != "" {
			l, err := ledger.OpenRead(eval.Stringify(v))
			if err != nil {
				fmt.Fprintf(os.Stderr, "cgp: ledger: %v\n", err)
				return 1
			}
			defer l.Close()
			opts.Ledger, opts.IsActive = l, sch.IsActive
		}
	} else if runnerName != "shell" && runnerName != "graphviz" && runnerName != "html" {
		fmt.Fprintf(os.Stderr, "cgp: unknown runner %q\n", runnerName)
		return 2
	}

	pl, err := plan.Build(prog, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	if err := plan.Explain(os.Stdout, pl); err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	if produced != nil {
		for t := range pl.Why {
			for _, o := range t.Outputs {
				produced[o] = ""
			}
		}
	}
	return 0
}
