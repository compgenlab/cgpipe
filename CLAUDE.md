# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

`cgpipe` is a small interpreted language and runner for generating and submitting job scripts — the Go rewrite of [cgpipe-jvm](https://github.com/compgen-io/cgpipe-jvm). It reads a `.cgp` pipeline, builds a dependency graph of *outputs*, decides what is stale, and renders/submits each target through a backend (local shell or a batch scheduler). It ships as a single static binary (pure Go, no CGO, no external dependencies) with an optional append-only (JSONL) job ledger for fast restarts at scale.

The language is specified in [`docs/language-spec.md`](docs/language-spec.md) — this is the design authority. **On a spec-vs-test discrepancy, default to the test being correct** (fix the spec, or fix the test first if the test itself is wrong). Behavior changes should update the spec in the same change.

## Commands

```sh
make                  # build host binary -> bin/cgp.<os>_<arch> (default goal)
make all              # cross-build all release targets (linux/macos × amd64/arm64)
make test             # go test ./...  (includes the fixture suite via TestFixtures)
make spec             # run the .cgp fixture suite against a freshly built host binary
make spec FLAGS=-v    # ...with a diff for every failure
make spec FLAGS=-u    # ...updating golden files from actual output
make run              # go run ./cmd/cgpipe
make clean
```

Lint (must pass in CI):

```sh
gofmt -l .            # must print nothing
go vet ./...
```

Run a single Go test: `go test ./internal/eval/ -run TestName`.

Run a single fixture: `tests/run.sh tests/build/simple/…​.cgp` (add `-v` for the diff, `-k` to keep the temp dir, `-u` to update goldens). `CGP_BIN=<path>` reuses a prebuilt binary instead of `go build`-ing one.

### Build gotchas

- **`GOWORK=off` is required** and the Makefile sets it. A parent `go.work` does not list this module, so plain `go build`/`go test` from a shell that inherits the workspace will break — run via `make`, or export `GOWORK=off` yourself.
- Binaries are labeled `macos`, not `darwin`. The Makefile normalizes `go env GOOS` (`darwin` → `macos`) so the host-binary target resolves on macOS; keep that mapping if you touch target names.
- CI (`.github/workflows/ci.yml`) runs `go build`, `go test`, and `make spec` on Linux (amd64/arm64) and macOS arm64, plus a gofmt/vet job.

## Testing model

Two layers, both run by `make test`:

- **Go unit tests** (`*_test.go`) — per-package.
- **Fixture suite** (`tests/run.sh`, wrapped by `internal/spectest` / `TestFixtures`) — real `.cgp` scripts run through the binary and diffed against checked-in golden files, so the language surface stays visible and every feature has an executable example. Three kinds:
  - `tests/lang/**` — scripts that `exit`; assert on `print` output (`.out`, optional `.args`/`.rc`/`.err`/`.env`).
  - `tests/build/**` — pass `-dr` and assert on the *rendered* shell script.
  - `tests/runners/<scheduler>/**` — submit to a **mock scheduler** (`internal/spectest/testdata/mocks/{slurm,sge,pbs,batchq}`) and compare the captured `submit-N.argv` / `submit-N.stdin` etc. against `<file>.expected/`.

When adding a language feature, add a fixture, not just a Go test.

## Architecture

The pipeline is a classic front-end → evaluator → backend flow. Source text flows through:

```
lexer → parser → ast → eval (→ Program) → plan.Build (→ Plan) → runner.Execute(Backend)
```

- **`internal/token`, `internal/lexer`** — tokens + source positions. The lexer has a special **capture mode** for `{{ … }}` shell bodies (raw text, not tokenized as cgpipe), terminated by a lone `}}`. The two block delimiters are the central lexical rule: `{ }` = cgpipe code (if/for), `{{ }}` = shell body.
- **`internal/parser`** — hand-rolled recursive-descent parser (keep it hand-rolled; keep error messages good). Produces `internal/ast`.
- **`internal/eval`** — walks the AST in *global* context: scope and assignment (`=`, `?=`, `+=`), control flow, expression/method evaluation, and **target collection**. `for` loops emit targets at eval time, so dynamic target generation happens here. Output is an `eval.Program` (the concrete dependency graph, plus vars, exports, stages). `body.go`/`interp.go` render shell bodies with `${…}` interpolation.
- **`internal/plan`** — decides *what* runs, independent of any runner: resolves goals, picks each output's producer (first rule whose inputs are satisfiable; wildcard instantiation), computes staleness (mtime-based, `-force`, `-ignore-mtime`, temp-output look-through), groups `job.array` members, and handles opportunistic targets and `@setup`/`@teardown`. With a ledger it also decides cross-run reuse: it takes the ledger's read side (`OwnerOf`) and the scheduler's `IsActive` probe as inputs (memoized per plan) — not a runner. `plan.Build` returns a `Plan`: ordered steps (job / array / reuse / opportunistic / special), each with its upstream dependencies; planning errors (cycles, "no rule to make") come back before anything is submitted. `plan.Graph` returns the reachable jobs with the same producer choice but no staleness (it never fails on a missing input) — used by graphviz and the html report. The run-scoped stat cache (`plan.Cache`) lives here too. The plan also records why each planned target runs (`Plan.Why`); `plan.Explain` prints a plan for `-explain` (`cmd/cgpipe/explain.go`), which plans with the same ledger/liveness inputs as a real run and executes nothing.
- **`internal/runner`** — `driver.go` is the executor: `runner.Build` plans and then `Execute`s, handing each step to a **`Backend`** in order and threading the returned job ids as dependencies (including collapsing a whole-array dependency to the array's base id, and element-wise `aftercorr`). A `Backend` only submits (`Submit`, optional `SubmitArray`) and runs `@postsubmit`; it makes no planning decisions (an optional `Reused` hook just reports a reuse). Backends:
  - `runner/shell` — default; prints the stale steps, in dependency order, as one flat bash script under `set -euo pipefail` (no per-step functions or subshells). With `cgp.runner.shell.autoexec` it instead runs each step on its own under `cgp.shell`, with the same shell options and the step's `job.setup` lines first.
  - `runner/sched` — the template-based scheduler backends (SLURM/SGE/PBS/BatchQ). Each `Scheduler` is a struct of submit command + template + dependency wiring; templates live in `runner/sched/templates`. A user can override just the template via `cgp.runner.<name>.template` or `~/.cgp/custom_template.cgp` (resolved in `newBackend`); `cgp show-template -r <name>` prints the built-in to scaffold one.
  - `runner/graphviz` — emits DOT from `plan.Graph`; `runner/report` — HTML status report over the same graph, with status read from the ledger.
- **`internal/ledger`** — optional append-only ledger: a **directory of JSONL files**, one per writer process (`<host>-<pid>-…​.jsonl`), folded into an in-memory view on read (last record wins per output, by a `(ts,host,pid,seq)` order). Records only **which job owns (last produced) which output**, plus inputs/edges. Stores **no job state** (the scheduler owns liveness) and **no file metadata** (the filesystem owns staleness). Core query: "who owns output X?" — used to wire dependencies on jobs from prior runs/earlier stages still in the queue. No cross-process lock (each writer owns its file); `Vacuum` compacts to `snapshot.jsonl`. Robust on NFS/Lustre, where a shared mmap'd DB file is not.

### Cross-cutting flows (start in `cmd/cgpipe/main.go`)

The CLI argument grammar is unusual and handled in `main.go` + `args.go`: single-hyphen `-dr/-force/-r/-manifest*` are **cgpipe options**; double-hyphen `--name value` are **script variables** (`-` → `_`; repeated flag builds a list; bare `--name` = `true`). The first bare arg is the pipeline file; later bare args are goals.

- **Config layering** (`loadConfigs`) — system `.cgprc` next to the binary, `/etc/cgp/config`, `~/.cgp/config`, then `CGP_ENV` / `CGP_RUN_ID`. Each layer is itself a cgpipe script, applied in priority order before the pipeline.
- **Manifest fan-out** (`-manifest*`) — run the pipeline once per row/file; columns/keys become variables (CLI vars override them). A shared stat cache stats common inputs once. graphviz/html runners emit one combined document instead of one per row.
- **Stage orchestration** (`orchestrate`) — a workflow whose `Program.Stages` is non-empty runs each stage as a standalone pipeline in declaration order, threading each stage's `export`s into later stages as `${name.export}`. `validateStageRefs` statically rejects a `${stage.x}` whose stage never exports `x`.

### Other packages

`internal/convert` (best-effort migrator from legacy cgpipe-jvm scripts; `cgpipe convert`), `internal/container` (container/GPU command wrapping), `internal/manifest` (tsv/csv/json/cgpipe loaders), `internal/lsp` (zero-dep language server, `cgpipe lsp`, used by the VSCode extension in `editor/vscode`), `internal/buildinfo` (version string, injected via `-ldflags` from `scripts/version.sh`).

## Conventions

- Standard library only — the module has **no external dependencies** (`go.mod` lists none). Keep it that way unless there's a compelling reason.
- `cgpipe`'s own `$(…)` command substitution runs at *render* time (even under `-dr`); use `\$(…)` to defer to the job's shell.
