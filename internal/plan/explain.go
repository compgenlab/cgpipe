package plan

import (
	"fmt"
	"io"
	"strings"

	"github.com/compgenlab/cgpipe/internal/eval"
)

// Explain writes a plan as a human-readable list: each job that would run (or
// be reused from the ledger), in execution order, with why and what it waits
// on. Targets that are up to date are not listed. It runs nothing.
//
//	run b.txt
//	    why: input a.txt is newer than output b.txt
//	    after: a.txt
func Explain(out io.Writer, p *Plan) error {
	// Jobs reused from the ledger, so a dependency on one names its job.
	owner := map[*eval.Target]string{}
	for _, s := range p.Steps {
		if s.Kind == Reuse {
			owner[s.Target] = s.JobID
		}
		for m, id := range s.Reused {
			owner[m] = id
		}
	}
	var b strings.Builder
	run, reused := 0, 0
	entry := func(action string, t *eval.Target, label string, deps []Dep) {
		fmt.Fprintf(&b, "%s %s\n", action, label)
		if why := p.Why[t]; why != "" {
			fmt.Fprintf(&b, "    why: %s\n", why)
		}
		if after := explainDeps(deps, owner); after != "" {
			fmt.Fprintf(&b, "    after: %s\n", after)
		}
	}
	for _, s := range p.Steps {
		switch s.Kind {
		case Job:
			run++
			entry("run", s.Target, Label(s.Target), s.Deps)
		case Reuse:
			reused++
			entry("reuse", s.Target, Label(s.Target)+" (active job "+s.JobID+")", nil)
		case Array:
			for i, m := range s.Members {
				label := fmt.Sprintf("%s [array task %d]", Label(m), s.Indices[i])
				if owner, ok := s.Reused[m]; ok {
					reused++
					entry("reuse", m, label+" (active job "+owner+")", nil)
					continue
				}
				run++
				entry("run", m, label, s.MemberDeps[m])
			}
		case Opportunistic:
			run++
			fmt.Fprintf(&b, "run %s: %s\n", Label(s.Target), strings.Join(s.Target.Inputs, " "))
			b.WriteString("    why: every input is available\n")
			if after := explainDeps(s.Deps, owner); after != "" {
				fmt.Fprintf(&b, "    after: %s\n", after)
			}
		case Special:
			fmt.Fprintf(&b, "run %s\n", Label(s.Target))
		}
	}
	switch {
	case run == 0 && reused == 0:
		b.WriteString("nothing to do: everything is up to date\n")
	case reused == 0:
		fmt.Fprintf(&b, "%s to run\n", plural(run, "job"))
	default:
		fmt.Fprintf(&b, "%s to run, %s reused\n", plural(run, "job"), plural(reused, "job"))
	}
	_, err := io.WriteString(out, b.String())
	return err
}

// explainDeps lists a step's dependencies: in-build producers by label (with
// the job id when the producer is reused from the ledger), jobs outside the
// build by id.
func explainDeps(deps []Dep, owner map[*eval.Target]string) string {
	var parts []string
	for _, d := range deps {
		if d.Producer != nil {
			label := Label(d.Producer)
			if id, ok := owner[d.Producer]; ok {
				label += " (active job " + id + ")"
			}
			parts = append(parts, label)
		} else {
			parts = append(parts, "job "+d.JobID)
		}
	}
	return strings.Join(parts, ", ")
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
