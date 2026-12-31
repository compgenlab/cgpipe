package shell

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/plan"
	"github.com/compgenlab/cgpipe/internal/runner"
)

// Options configures a shell run.
type Options struct {
	Goals    []string // explicit targets to build; empty => program default
	DryRun   bool     // render scripts instead of executing
	AutoExec bool     // execute the assembled script instead of emitting it
	Force    bool     // rebuild regardless of staleness
	// IgnoreMtime: existence-only staleness (no output-older-than-input check)
	IgnoreMtime bool
	Dir         string      // working directory for jobs (default: current)
	Cache       *plan.Cache // run-scoped stat cache (a path is stat'd once per run)
	Out         io.Writer   // emitted script / dry-run output (default os.Stdout)
	Stdout      io.Writer   // job stdout when executing (default os.Stdout)
	Stderr      io.Writer   // job stderr when executing (default os.Stderr)
	// Pending / Produced thread a workflow's stages together (see runner.Options).
	Pending  map[string]plan.Pending
	Produced map[string]string
}

// stepPrelude starts every step's script: the same shell options as the emitted
// script's header, so a step behaves the same whether it is emitted and run as
// one script or executed directly (autoexec, `cgp sub`). Without it, a failing
// command in the middle of a body would not fail the step.
const stepPrelude = "set -euo pipefail\n"

// Run builds the program's goals with the local shell. By default it assembles
// the stale targets into one runnable bash script (in dependency order) and
// writes it to Out — it does NOT execute. Set AutoExec (cgp.runner.shell.autoexec)
// to run the bodies instead. -dr (DryRun) always emits, never executes.
func Run(p *eval.Program, opts Options) error {
	defaults(&opts)
	b := &backend{prog: p, opts: opts, emit: opts.DryRun || !opts.AutoExec, shell: shellOf(p)}
	if b.emit {
		fmt.Fprint(opts.Out, "#!/usr/bin/env bash\nset -euo pipefail\n\n")
	}
	return runner.Build(p, b, runner.Options{Goals: opts.Goals, Dir: opts.Dir, Cache: opts.Cache, Force: opts.Force, IgnoreMtime: opts.IgnoreMtime,
		Pending: opts.Pending, Produced: opts.Produced})
}

// SubmitOne renders a single target (used by `cgp sub`). Unlike the pipeline
// runner it executes by default — `cgp sub` is an explicit one-off — emitting
// only under -dr.
func SubmitOne(p *eval.Program, t *eval.Target, opts Options) error {
	defaults(&opts)
	b := &backend{prog: p, opts: opts, emit: opts.DryRun, shell: shellOf(p)}
	_, err := b.Submit(t, nil)
	return err
}

func defaults(opts *Options) {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
}

type backend struct {
	prog  *eval.Program
	opts  Options
	emit  bool   // emit the script (default / dry-run) rather than execute
	shell string // the shell a step runs under when executed (cgp.shell)
}

// shellOf returns the shell to execute steps with: cgp.shell, else bash.
func shellOf(p *eval.Program) string {
	if v, ok := p.Get("cgp.shell"); ok {
		if s := eval.Stringify(v); s != "" {
			return s
		}
	}
	return "bash"
}

// run executes one step's script with the configured shell.
func (b *backend) run(script string) error {
	cmd := exec.Command(b.shell, "-c", stepPrelude+script)
	cmd.Dir = b.opts.Dir
	cmd.Stdout = b.opts.Stdout
	cmd.Stderr = b.opts.Stderr
	return cmd.Run()
}

// PostSubmit runs the @postsubmit body for the just-run job (locally, as the
// shell runner already is on the submit host).
func (b *backend) PostSubmit(job *eval.Target, jobID string) error {
	body, err := b.prog.RenderPostsubmit(job, jobID)
	if err != nil || body == "" {
		return err
	}
	if b.emit {
		fmt.Fprintf(b.opts.Out, "# ---- @postsubmit (%s) ----\n%s\n\n", plan.Label(job), body)
		return nil
	}
	if err := b.run(body); err != nil {
		return fmt.Errorf("@postsubmit (%s): %w", plan.Label(job), err)
	}
	return nil
}

// Submit renders the target body and runs it with the configured shell
// (synchronously, so dependencies have already run). The job's `job.setup`
// lines come first, as in a scheduler's submission script. It returns no job id.
func (b *backend) Submit(t *eval.Target, _ []string) (string, error) {
	vars, body, err := b.prog.JobContext(t)
	if err != nil {
		return "", err
	}
	script := setupLines(vars) + body
	label := plan.Label(t)
	if b.emit {
		fmt.Fprintf(b.opts.Out, "# ---- %s ----\n%s\n\n", label, script)
		return "", nil
	}
	if err := b.run(script); err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	return "", nil
}

// setupLines renders a job's `job.setup` list, one shell line each.
func setupLines(vars map[string]eval.Value) string {
	v, ok := vars["job.setup"]
	if !ok {
		return ""
	}
	var sb strings.Builder
	if l, ok := v.(eval.ListVal); ok {
		for _, e := range l {
			sb.WriteString(eval.Stringify(e))
			sb.WriteByte('\n')
		}
	} else if s := eval.Stringify(v); s != "" {
		sb.WriteString(s)
		sb.WriteByte('\n')
	}
	return sb.String()
}
