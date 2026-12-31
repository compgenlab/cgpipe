// Command cgpipe runs a pipeline described in a .cgp file by rendering and
// executing its targets with the local shell (no scheduler).
//
// See docs/language-spec.md for the language.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/compgenlab/cgpipe/internal/ast"
	"github.com/compgenlab/cgpipe/internal/buildinfo"
	"github.com/compgenlab/cgpipe/internal/debug"
	"github.com/compgenlab/cgpipe/internal/eval"
	"github.com/compgenlab/cgpipe/internal/ledger"
	"github.com/compgenlab/cgpipe/internal/parser"
	"github.com/compgenlab/cgpipe/internal/plan"
	"github.com/compgenlab/cgpipe/internal/runner/graphviz"
	"github.com/compgenlab/cgpipe/internal/runner/report"
	"github.com/compgenlab/cgpipe/internal/runner/sched"
	"github.com/compgenlab/cgpipe/internal/runner/shell"
)

// loadConfigs discovers and parses the config layers (system, then user, then
// CGP_ENV / CGP_RUN_ID), each itself a cgpipe script, in resolution order.
func loadConfigs() ([]eval.ConfigFile, error) {
	var cfgs []eval.ConfigFile
	addSrc := func(name, dir, src string) error {
		f, err := parser.Parse(src, name)
		if err != nil {
			return fmt.Errorf("config %s: %w", name, err)
		}
		cfgs = append(cfgs, eval.ConfigFile{Dir: dir, File: f})
		return nil
	}
	addFile := func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil // a missing config file is fine
			}
			return err // surface real errors (e.g. permission denied) instead of silently skipping
		}
		return addSrc(path, filepath.Dir(path), string(b))
	}
	// Server-wide global config next to the installed cgpipe binary (lowest priority).
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if err := addFile(filepath.Join(filepath.Dir(exe), ".cgprc")); err != nil {
			return nil, err
		}
	}
	if err := addFile("/etc/cgp/config"); err != nil {
		return nil, err
	}
	if home, err := os.UserHomeDir(); err == nil {
		if err := addFile(filepath.Join(home, ".cgp", "config")); err != nil {
			return nil, err
		}
	}
	envSrc := os.Getenv("CGP_ENV")
	if rid := os.Getenv("CGP_RUN_ID"); rid != "" {
		envSrc += "\ncgp.run_id = \"" + rid + "\""
	}
	if strings.TrimSpace(envSrc) != "" {
		cwd, _ := os.Getwd()
		if err := addSrc("CGP_ENV", cwd, envSrc); err != nil {
			return nil, err
		}
	}
	return cfgs, nil
}

const usage = `cgp — run a .cgp pipeline

usage:
    cgp [options] <pipeline.cgp> [goal ...] [--name value ...]
    cgp sub [options] <command ...> [-- file ...]   (one-off job / fan-out; see cgp sub -h)
    cgp ledger {dump|search|status|vacuum} <dir>   (see cgp ledger)
    cgp status [--json] [-r RUNNER] [<dir>]   (each job's normalized live state; --json for tools)
    cgp doctor                             (check the environment for job submission; suggest config)
    cgp show-template -r <runner>          (print a scheduler's built-in submission template)
    cgp lsp                                (run the language server over stdio; for editors)
    cgp version

options (single hyphen):
    -h, --help   show this help (after a pipeline file, shows that script's help)
    -dr          dry run: render scripts instead of executing/submitting
                 (note: cgpipe's own $(…) command substitution is evaluated while
                 rendering, so it still runs under -dr; use \$(…) to defer to
                 the job's shell)
    -explain     list the jobs that would run and why (missing output, newer
                 input, rebuilt upstream, …), without running or submitting
                 anything; with a scheduler runner and cgp.ledger, active
                 ledger jobs are checked exactly as a real run would
    -force       rebuild every target in the goal graph, ignoring staleness
    -ignore-mtime
                 staleness by existence only: rerun a job only if an output is
                 missing or an upstream job runs; input/output timestamps are
                 not compared (also via cgp.ignore_mtime)
    -r NAME      runner: shell (default), slurm, sge, pbs, batchq, graphviz, html
                 (graphviz=DOT to stdout; html=status report reading the ledger)
                 (also set via cgp.runner in the script/config)
    -debug N     trace what the interpreter/runner is doing, to stderr; N=1..5
                 (more detail as N grows; also via CGP_DEBUG=N)

Script variables use a double hyphen: --name value (or --name=value). A bare
--name (no value) sets name=true; hyphens in a name become underscores
(--hp-dist sets hp_dist); a repeated flag builds a list (--x a --x b => [a, b]).
A bare argument is a goal (target) to build. With no goal, cgp builds @default
(or the first defined target).
`

// printUsage writes the help text followed by the version footer (e.g.
// "cgp v0.1.2-dev-abcdef").
func printUsage(w io.Writer) {
	fmt.Fprint(w, usage)
	fmt.Fprintf(w, "\ncgp %s\n", buildinfo.Version)
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stderr)
		return 2
	}

	switch args[0] {
	case "help":
		printUsage(os.Stdout)
		return 0
	case "version":
		fmt.Printf("cgp %s\n", buildinfo.Version)
		return 0
	case "ledger":
		return runLedger(args[1:])
	case "status":
		return runStatus(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "sub":
		return runSub(args[1:])
	case "convert":
		return runConvert(args[1:])
	case "show-template":
		return runShowTemplate(args[1:])
	case "lsp":
		return runLSP(args[1:])
	}

	// Pipeline run. cgpipe options (single hyphen) and script variables (--name)
	// may appear before or after the pipeline file; the first bare argument is
	// the pipeline file, any later bare arguments are goals.
	file := ""
	vars := map[string]eval.Value{}
	var goals []string
	dryRun := false
	force := false
	ignoreMtime := false
	explain := false
	showHelp := false
	runnerName := ""
	debugLevel := 0
	debugFromFlag := false

	rest := args
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case strings.HasPrefix(a, "--"):
			// double hyphen: a script variable. --name=value (explicit), --name
			// value (the next token, unless it's another option), or a bare --name
			// boolean flag. Hyphens in the name become underscores; a repeated flag
			// builds a list.
			nv := a[2:]
			// A bare `--help` is cgpipe's help request (the universal spelling),
			// equivalent to `-h` — not a script variable. `--help=value` is still a
			// variable, so a script that really wants a `help` var can set it.
			if nv == "help" {
				showHelp = true
				continue
			}
			if eq := strings.IndexByte(nv, '='); eq >= 0 {
				addCLIVar(vars, cliVarName(nv[:eq]), eval.ParseScalar(nv[eq+1:]))
				continue
			}
			if i+1 < len(rest) && !isOptionToken(rest[i+1]) {
				i++
				addCLIVar(vars, cliVarName(nv), eval.ParseScalar(rest[i]))
			} else {
				addCLIVar(vars, cliVarName(nv), eval.BoolVal(true))
			}
		case len(a) > 1 && a[0] == '-':
			// single hyphen: a cgpipe option
			switch a {
			case "-dr":
				dryRun = true
			case "-force":
				force = true
			case "-explain":
				explain = true
			case "-ignore-mtime":
				ignoreMtime = true
			case "-h":
				showHelp = true
			case "-r":
				if i+1 >= len(rest) {
					fmt.Fprintln(os.Stderr, "cgp: option -r needs a value")
					return 2
				}
				i++
				runnerName = rest[i]
			case "-debug":
				if i+1 >= len(rest) {
					fmt.Fprintln(os.Stderr, "cgp: option -debug needs a numeric level (1-5)")
					return 2
				}
				i++
				n, err := strconv.Atoi(rest[i])
				if err != nil {
					fmt.Fprintf(os.Stderr, "cgp: -debug needs a numeric level, got %q\n", rest[i])
					return 2
				}
				debugLevel = n
				debugFromFlag = true
			default:
				fmt.Fprintf(os.Stderr, "cgp: unknown option %s\n", a)
				return 2
			}
		default:
			if file == "" {
				file = a // the first bare argument is the pipeline file
			} else {
				goals = append(goals, a)
			}
		}
	}

	// -h/--help with no pipeline file: cgpipe's own help. (With a file, help resolves
	// to that script's help text after it is parsed, below.)
	if showHelp && file == "" {
		printUsage(os.Stdout)
		return 0
	}

	if file == "" {
		fmt.Fprintln(os.Stderr, "cgp: no pipeline file given")
		printUsage(os.Stderr)
		return 2
	}

	if os.Getenv("CGP_DRYRUN") != "" {
		dryRun = true
	}

	// Debug verbosity: an explicit -debug flag wins; otherwise CGP_DEBUG. Set it
	// before configs/eval/run so every phase can trace.
	if !debugFromFlag {
		if v := strings.TrimSpace(os.Getenv("CGP_DEBUG")); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				debugLevel = n
			}
		}
	}
	debug.SetLevel(debugLevel)

	src, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}

	f, err := parser.Parse(string(src), file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}

	if showHelp {
		if f.Help != "" {
			fmt.Println(f.Help)
		} else {
			fmt.Fprintf(os.Stderr, "cgp: %s has no help text\n", file)
		}
		return 0
	}

	cfgs, err := loadConfigs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}

	return runPipeline(f, file, cfgs, vars, goals, runnerName, dryRun, force, ignoreMtime, explain, plan.NewCache())
}

// runPipeline evaluates the (already-parsed) pipeline with the given variables
// and runs it through the selected runner, sharing the stat cache.
func runPipeline(f *ast.File, file string, cfgs []eval.ConfigFile, vars map[string]eval.Value, goals []string, runnerName string, dryRun, force, ignoreMtime, explain bool, cache *plan.Cache) int {
	prog, err := eval.Run(f, eval.Options{File: file, Configs: cfgs, Vars: vars, DryRun: dryRun})
	if err != nil {
		var ex *eval.ExitError
		if errors.As(err, &ex) {
			return ex.Code
		}
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	if len(prog.Stages) > 0 {
		return orchestrate(prog, cfgs, runnerName, dryRun, force, ignoreMtime, explain)
	}
	return dispatchRun(prog, file, goals, runnerName, dryRun, force, ignoreMtime, explain, nil, cache)
}

// dispatchRun runs an evaluated program through the selected runner (or, with
// -explain, only plans it and prints the plan). st links a workflow stage to
// the stages before and after it (nil outside a workflow).
func dispatchRun(prog *eval.Program, file string, goals []string, runnerName string, dryRun, force, ignoreMtime, explain bool, st *stageLink, cache *plan.Cache) int {
	// cgp.ignore_mtime (script/config) turns on existence-only staleness; the
	// -ignore-mtime flag turns it on regardless.
	if v, ok := prog.Get("cgp.ignore_mtime"); ok && eval.Truthy(v) {
		ignoreMtime = true
	}
	name := runnerName
	if name == "" {
		if v, ok := prog.Get("cgp.runner"); ok {
			name = eval.Stringify(v)
		}
	}
	if name == "" {
		name = "shell"
	}

	var pending map[string]plan.Pending
	var produced map[string]string
	var drySeq *int
	if st != nil {
		pending, produced, drySeq = st.pending, st.produced, &st.drySeq
	}
	if explain {
		return runExplain(prog, name, plan.Options{Goals: goals, Cache: cache, Force: force, IgnoreMtime: ignoreMtime, Pending: pending}, produced)
	}
	if name == "shell" {
		autoexec := false
		if v, ok := prog.Get("cgp.runner.shell.autoexec"); ok {
			autoexec = eval.Truthy(v)
		}
		if err := shell.Run(prog, shell.Options{Goals: goals, DryRun: dryRun, AutoExec: autoexec, Force: force, IgnoreMtime: ignoreMtime, Cache: cache,
			Pending: pending, Produced: produced}); err != nil {
			fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
			return 1
		}
		return 0
	}
	if name == "graphviz" {
		if err := graphviz.Run(prog, goals, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
			return 1
		}
		return 0
	}
	if name == "html" {
		return runReport(prog, file, goals, os.Stdout)
	}
	sch, ok := sched.For(name)
	if !ok {
		fmt.Fprintf(os.Stderr, "cgp: unknown runner %q (have: shell, graphviz, html, %s)\n", name, strings.Join(sched.Names(), ", "))
		return 2
	}
	if err := sched.Run(prog, sch, sched.Options{Goals: goals, DryRun: dryRun, Force: force, IgnoreMtime: ignoreMtime, Pipeline: file, Cache: cache,
		Pending: pending, Produced: produced, DrySeq: drySeq}); err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	return 0
}

// runReport renders an HTML status report of one pipeline's DAG to out.
func runReport(prog *eval.Program, file string, goals []string, out io.Writer) int {
	g := graphviz.Build(prog, goals)
	if err := report.Run(g, precomputeStatus(prog, g), file, out); err != nil {
		fmt.Fprintf(os.Stderr, "cgp: %v\n", err)
		return 1
	}
	return 0
}

// precomputeStatus resolves every node's status now (disk existence → the
// ledger's owning job → the script-configured scheduler's live state) and
// returns a lookup over that snapshot. The ledger is opened read-only and closed
// here, so the snapshot does not hold the ledger open while rendering.
func precomputeStatus(prog *eval.Program, g graphviz.Graph) func(string) report.State {
	var sch *sched.Scheduler
	if v, ok := prog.Get("cgp.runner"); ok {
		if s, found := sched.For(eval.Stringify(v)); found {
			sch = &s
		}
	}
	var lg *ledger.Ledger
	if v, ok := prog.Get("cgp.ledger"); ok && eval.Stringify(v) != "" {
		if l, err := ledger.OpenRead(eval.Stringify(v)); err == nil {
			lg = l
			defer lg.Close()
		}
	}
	one := func(name string) report.State {
		if _, err := os.Stat(name); err == nil {
			return report.Done // present on disk ⇒ produced
		}
		if lg == nil {
			return report.Pending
		}
		owner, ok, err := lg.OwnerOf(name)
		if err != nil || !ok || owner == "" {
			return report.Pending
		}
		if sch != nil && sch.State != nil {
			switch sch.State(owner) {
			case "queued":
				return report.Queued
			case "running":
				return report.Running
			case "done":
				return report.Done
			case "failed":
				return report.Failed
			}
		}
		if sch != nil && sch.IsActive != nil {
			if sch.IsActive(owner) {
				return report.Running
			}
			return report.Failed // owning job gone, output missing
		}
		return report.Running // owner exists but no scheduler to probe
	}
	snap := map[string]report.State{}
	for _, n := range g.Nodes {
		snap[n.Name] = one(n.Name)
	}
	return func(name string) report.State { return snap[name] }
}

var stageRefRe = regexp.MustCompile(`\$\{\s*([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)`)

// orchestrate runs a workflow's stages in declaration order, threading each
// stage's exports (as ${name.export}) into the variables of later stages. Each
// stage gets a fresh stat cache, since a later stage reads an earlier stage's
// freshly produced outputs (so they must not be cached as missing).
func orchestrate(wf *eval.Program, cfgs []eval.ConfigFile, runnerName string, dryRun, force, ignoreMtime, explain bool) int {
	wfVars := wf.Vars()
	link := &stageLink{pending: map[string]plan.Pending{}}
	// Parse each stage file at most once, shared between validation and the run
	// loop below (a stage file is otherwise read+parsed by both). Keyed by the
	// resolved path, so a stage whose file depends on a prior stage's export still
	// parses correctly when orchestration reaches it.
	pc := parseCache{}
	if code := validateStageRefs(wf, wfVars, pc); code != 0 {
		return code
	}
	for _, st := range wf.Stages {
		name, err := eval.Interpolate(st.Name, wfVars)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cgp: stage name: %v\n", err)
			return 1
		}
		subfile, err := eval.Interpolate(st.File, wfVars)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cgp: stage %s file: %v\n", name, err)
			return 1
		}
		subVars := map[string]eval.Value{}
		for i := 0; i < len(st.Args); i++ {
			a, err := eval.Interpolate(st.Args[i], wfVars)
			if err != nil {
				fmt.Fprintf(os.Stderr, "cgp: stage %s args: %v\n", name, err)
				return 1
			}
			if !strings.HasPrefix(a, "--") {
				fmt.Fprintf(os.Stderr, "cgp: stage %s: expected --name, got %q\n", name, a)
				return 2
			}
			nv := a[2:]
			if eq := strings.IndexByte(nv, '='); eq >= 0 {
				addCLIVar(subVars, cliVarName(nv[:eq]), eval.ParseScalar(nv[eq+1:]))
				continue
			}
			// next token is the value, unless it's another --flag (then boolean)
			if i+1 < len(st.Args) && !isOptionToken(st.Args[i+1]) {
				i++
				val, err := eval.Interpolate(st.Args[i], wfVars)
				if err != nil {
					fmt.Fprintf(os.Stderr, "cgp: stage %s args: %v\n", name, err)
					return 1
				}
				addCLIVar(subVars, cliVarName(nv), eval.ParseScalar(val))
			} else {
				addCLIVar(subVars, cliVarName(nv), eval.BoolVal(true))
			}
		}

		sf, err := pc.load(subfile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cgp: stage %s: %v\n", name, err)
			return 1
		}
		subProg, err := eval.Run(sf, eval.Options{File: subfile, Configs: cfgs, Vars: subVars, DryRun: dryRun})
		if err != nil {
			var ex *eval.ExitError
			if errors.As(err, &ex) {
				return ex.Code
			}
			fmt.Fprintf(os.Stderr, "cgp: stage %s: %v\n", name, err)
			return 1
		}
		if explain {
			fmt.Printf("== stage %s (%s)\n", name, subfile)
		}
		link.produced = map[string]string{}
		if code := dispatchRun(subProg, subfile, nil, runnerName, dryRun, force, ignoreMtime, explain, link, plan.NewCache()); code != 0 {
			return code
		}
		// Later stages treat this stage's outputs as coming, depending on the
		// jobs that produce them.
		for out, id := range link.produced {
			link.pending[out] = plan.Pending{Stage: name, JobID: id}
		}
		for k, v := range subProg.Exports {
			wfVars[name+"."+k] = v
		}
	}
	return 0
}

// validateStageRefs is a best-effort static check: a ${NAME.X} reference to a
// declared stage NAME whose file never exports X is a typo and fails fast.
// (Conditional exports that don't fire are caught at runtime when referenced.)
func validateStageRefs(wf *eval.Program, wfVars map[string]eval.Value, pc parseCache) int {
	exports := map[string]map[string]bool{}
	for _, st := range wf.Stages {
		name, err := eval.Interpolate(st.Name, wfVars)
		if err != nil {
			continue
		}
		subfile, err := eval.Interpolate(st.File, wfVars)
		if err != nil {
			continue
		}
		sf, err := pc.load(subfile)
		if err != nil {
			continue
		}
		set := map[string]bool{}
		for _, e := range eval.ExportNames(sf) {
			set[e] = true
		}
		exports[name] = set
	}
	for _, st := range wf.Stages {
		for _, a := range append([]string{st.File}, st.Args...) {
			for _, m := range stageRefRe.FindAllStringSubmatch(a, -1) {
				stage, exp := m[1], m[2]
				set, known := exports[stage]
				if known && !set[exp] {
					fmt.Fprintf(os.Stderr, "cgp: reference ${%s.%s}, but stage %q exports no %q\n", stage, exp, stage, exp)
					return 1
				}
			}
		}
	}
	return 0
}

// parseCache memoizes parsed stage files by resolved path, so a file referenced
// by both stage-ref validation and the orchestration run is read and parsed once.
type parseCache map[string]*ast.File

// load returns the parsed file at path, parsing (and caching) it on first use. A
// read or parse error is returned and not cached, so a later caller still sees it.
func (pc parseCache) load(path string) (*ast.File, error) {
	if f, ok := pc[path]; ok {
		return f, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := parser.Parse(string(src), path)
	if err != nil {
		return nil, err
	}
	pc[path] = f
	return f, nil
}

// cliVarName normalizes a command-line variable name: hyphens become underscores
// so `--hp-dist` sets the cgpipe identifier `hp_dist` (identifiers can't contain
// hyphens). `--hp_dist` is therefore equivalent.
func cliVarName(s string) string { return strings.ReplaceAll(s, "-", "_") }

// isOptionToken reports whether a token looks like an option/flag (starts with
// `-`), so it should not be consumed as the value of a preceding --name.
func isOptionToken(s string) bool { return len(s) > 0 && s[0] == '-' }

// addCLIVar sets a command-line variable, building a list when the same name is
// given more than once (e.g. `--x a --x b` ⇒ x = [a, b]).
func addCLIVar(vars map[string]eval.Value, name string, v eval.Value) {
	if prev, ok := vars[name]; ok {
		if lst, isList := prev.(eval.ListVal); isList {
			// Copy rather than append in place: the same backing array can be
			// shared across repeated runs, so a mutating append could alias
			// another run's list.
			vars[name] = append(append(eval.ListVal{}, lst...), v)
		} else {
			vars[name] = eval.ListVal{prev, v}
		}
		return
	}
	vars[name] = v
}
