# 1. Your first pipeline

A cgpipe pipeline is a list of **rules**: *this output is made from these inputs,
by running this shell*. Here is [`first.cgp`](../../examples/quickstart/first.cgp),
which trims one sample's reads and then summarizes them:

```
%.trimmed.fq: data/%.fq {{
    awk 'NR%4==1 {h=$0} NR%4==2 {s=$0; sub(/N+$/, "", s)}
         NR%4==0 {if (length(s) >= 12) print h "\n" s "\n+\n" substr($0, 1, length(s))}' \
        ${input} > ${output}
}}

%.stats.tsv: %.trimmed.fq {{
    awk -v s=${stem} 'NR%4==2 {n++; len += length($0); gc += gsub(/[GC]/, "")}
         END {printf "%s\t%d\t%.1f\t%.1f\n", s, n, len/n, 100*gc/len}' \
        ${input} > ${output}
}}

@default: s1.stats.tsv
```

How to read it:

- **`output: inputs {{ … }}`** is a rule. Between `{{` and `}}` is ordinary shell,
  passed through as written (cgp only strips each line's indentation). The awk
  program, its `$0`, its braces and its `\n` need no escaping.
- **`%`** is a wildcard. Asking for `s1.stats.tsv` makes `%` = `s1`, so cgp needs
  `s1.trimmed.fq`, which the first rule makes from `data/s1.fq`.
- **`${input}`, `${output}`, `${stem}`** are filled in by cgp. `${…}` is the only
  syntax cgp looks for in the shell.
- **`@default`** is what to build when you don't name anything.

## See what will run

`-dr` (dry run) prints the script without running anything:

```console
$ cgp -dr first.cgp
#!/usr/bin/env bash
set -euo pipefail

# ---- s1.trimmed.fq ----

awk 'NR%4==1 {h=$0} NR%4==2 {s=$0; sub(/N+$/, "", s)}
NR%4==0 {if (length(s) >= 12) print h "\n" s "\n+\n" substr($0, 1, length(s))}' \
data/s1.fq > s1.trimmed.fq


# ---- s1.stats.tsv ----

awk -v s=s1 'NR%4==2 {n++; len += length($0); gc += gsub(/[GC]/, "")}
END {printf "%s\t%d\t%.1f\t%.1f\n", s, n, len/n, 100*gc/len}' \
s1.trimmed.fq > s1.stats.tsv
```

This is exactly what will run.

## Run it

By default cgp prints the script rather than running it, so you decide what
happens next. Pipe it to `bash`:

```console
$ cgp first.cgp | bash
$ cat s1.stats.tsv
s1	22	20.0	41.4
```

That's 22 reads after trimming, a mean length of 20 and 41.4% GC. (To have cgp run
the steps itself, set `cgp.runner.shell.autoexec = true` in your
[config](../14-Configuration_Reference.md).)

## Run it again

Like `make`, cgp only runs a step when its output is missing or older than its
inputs. `-explain` says what would run, and why:

```console
$ cgp -explain first.cgp
nothing to do: everything is up to date

$ touch data/s1.fq
$ cgp -explain first.cgp
run s1.trimmed.fq
    why: input data/s1.fq is newer than output s1.trimmed.fq
run s1.stats.tsv
    why: input s1.trimmed.fq will be rebuilt
    after: s1.trimmed.fq
2 jobs to run
```

**Next → [Every sample at once](02-fan-out.md)**
