# 2. Every sample at once

Real projects have a sample sheet. [`data/samples.tsv`](../../examples/quickstart/data/samples.tsv):

```
sample	fastq
s1	data/s1.fq
s2	data/s2.fq
s3	data/s3.fq
```

[`qc.cgp`](../../examples/quickstart/qc.cgp) reads it, makes a trimming job for
every row, then gathers one cohort table:

```
samples ?= "data/samples.tsv"

var stats
for row in open(samples).read_tsv() {
    s = row["sample"]
    stats += s + ".stats.tsv"

    ${s}.trimmed.fq: ${row["fastq"]} {{
        awk '…trim…' ${input} > ${output}
    }}
}

%.stats.tsv: %.trimmed.fq {{
    awk -v s=${stem} '…stats…' ${input} > ${output}
}}

cohort.stats.tsv: @{stats} {{
    printf 'sample\treads\tmean_len\tgc_pct\n' > ${output}
    cat ${input} >> ${output}
}}

@default: cohort.stats.tsv
```

(The awk programs are the same as on page 1.)

- **`samples ?= "…"`** sets a default. Override it from the command line with
  `cgp qc.cgp --samples other.tsv`.
- **`for row in open(samples).read_tsv()`** loops over the sheet. Each `row` is a
  map from column name to value. A rule written inside the loop is a new rule for
  each sample, so the loop is how you fan out. You don't need a special operator.
- **`var stats`** declares a list before the loop, so it's still there after it.
  `stats +=` adds each sample's output to it.
- **`@{stats}`** expands to every item in the list. Because the cohort rule needs
  all of them, it runs last: that's the gather.

Values from the sheet keep their text: a sample named `007` stays `007`.

```console
$ cgp -explain qc.cgp | tail -4
run cohort.stats.tsv
    why: input s1.stats.tsv will be rebuilt
    after: s1.stats.tsv, s2.stats.tsv, s3.stats.tsv
7 jobs to run
$ cgp qc.cgp | bash
$ cat cohort.stats.tsv
sample	reads	mean_len	gc_pct
s1	22	20.0	41.4
s2	26	20.0	42.3
s3	18	20.0	43.9
```

Add a fourth row to the sheet and run again: only the new sample's jobs and the
cohort table run.

**Next → [Align, then call variants](03-align-then-call.md)**
