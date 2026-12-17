// Package runner executes a plan (see package plan): it hands each step to a
// Backend to run or submit, in order, threading the returned job ids as
// dependencies. Deciding *what* runs (goals, rule choice, staleness, arrays,
// ledger reuse) is the plan package's job. The shell runner (subpackage shell)
// renders to bash and is the default; the scheduler runners (slurm, sge, pbs,
// batchq) are template-based Backends over the same executor. The graphviz and
// html runners draw the plan's graph instead of executing it.
//
// See docs/language-spec.md §11 (cgp.runner.*).
package runner
