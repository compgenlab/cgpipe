# 5. Compared with Snakemake and Nextflow

Here is page 2's pipeline (trim, stats, cohort table, driven by a sample sheet)
written for each tool. The cgpipe version is the tested
[`qc.cgp`](../../examples/quickstart/qc.cgp). The Snakemake and Nextflow versions
are written to be equivalent, but they are illustrative: they are not run by this
project's tests.

## cgpipe

```
samples ?= "data/samples.tsv"

var stats
for row in open(samples).read_tsv() {
    s = row["sample"]
    stats += s + ".stats.tsv"

    ${s}.trimmed.fq: ${row["fastq"]} {{
        awk 'NR%4==1 {h=$0} NR%4==2 {s=$0; sub(/N+$/, "", s)}
             NR%4==0 {if (length(s) >= 12) print h "\n" s "\n+\n" substr($0, 1, length(s))}' \
            ${input} > ${output}
    }}
}

# One rule covers every sample's stats (`%` is the sample name).
%.stats.tsv: %.trimmed.fq {{
    awk -v s=${stem} 'NR%4==2 {n++; len += length($0); gc += gsub(/[GC]/, "")}
         END {printf "%s\t%d\t%.1f\t%.1f\n", s, n, len/n, 100*gc/len}' \
        ${input} > ${output}
}}

# The gather: it needs every sample's stats, so it runs after all of them.
cohort.stats.tsv: @{stats} {{
    printf 'sample\treads\tmean_len\tgc_pct\n' > ${output}
    cat ${input} >> ${output}
}}

@default: cohort.stats.tsv
```

## Snakemake

```python
import csv

with open("data/samples.tsv") as f:
    SAMPLES = {r["sample"]: r["fastq"] for r in csv.DictReader(f, delimiter="\t")}

rule all:
    input: "cohort.stats.tsv"

rule trim:
    input: lambda wc: SAMPLES[wc.sample]
    output: "{sample}.trimmed.fq"
    shell:
        r"""
        awk 'NR%4==1 {{h=$0}} NR%4==2 {{s=$0; sub(/N+$/, "", s)}}
             NR%4==0 {{if (length(s) >= 12) print h "\n" s "\n+\n" substr($0, 1, length(s))}}' \
            {input} > {output}
        """

rule stats:
    input: "{sample}.trimmed.fq"
    output: "{sample}.stats.tsv"
    shell:
        r"""
        awk -v s={wildcards.sample} 'NR%4==2 {{n++; len += length($0); gc += gsub(/[GC]/, "")}}
             END {{printf "%s\t%d\t%.1f\t%.1f\n", s, n, len/n, 100*gc/len}}' \
            {input} > {output}
        """

rule cohort:
    input: expand("{sample}.stats.tsv", sample=SAMPLES)
    output: "cohort.stats.tsv"
    shell:
        r"""
        printf 'sample\treads\tmean_len\tgc_pct\n' > {output}
        cat {input} >> {output}
        """
```

## Nextflow (DSL2)

```groovy
params.samples = "data/samples.tsv"

process TRIM {
    input:
    tuple val(sample), path(fq)

    output:
    tuple val(sample), path("${sample}.trimmed.fq")

    script:
    """
    awk 'NR%4==1 {h=\$0} NR%4==2 {s=\$0; sub(/N+\$/, "", s)}
         NR%4==0 {if (length(s) >= 12) print h "\\n" s "\\n+\\n" substr(\$0, 1, length(s))}' \\
        ${fq} > ${sample}.trimmed.fq
    """
}

process STATS {
    input:
    tuple val(sample), path(fq)

    output:
    path "${sample}.stats.tsv"

    script:
    """
    awk -v s=${sample} 'NR%4==2 {n++; len += length(\$0); gc += gsub(/[GC]/, "")}
         END {printf "%s\\t%d\\t%.1f\\t%.1f\\n", s, n, len/n, 100*gc/len}' \\
        ${fq} > ${sample}.stats.tsv
    """
}

process COHORT {
    publishDir ".", mode: "copy"

    input:
    path stats

    output:
    path "cohort.stats.tsv"

    script:
    """
    printf 'sample\\treads\\tmean_len\\tgc_pct\\n' > cohort.stats.tsv
    cat ${stats} >> cohort.stats.tsv
    """
}

workflow {
    Channel.fromPath(params.samples)
        | splitCsv(header: true, sep: "\t")
        | map { row -> tuple(row.sample, file(row.fastq)) }
        | TRIM
        | STATS
        | collect
        | COHORT
}
```

## What's different

| | cgpipe | Snakemake | Nextflow |
|---|---|---|---|
| Lines (no blanks or comments) | 21 | 31 | 46 |
| To install | one static binary | Python and the `snakemake` package (usually a conda environment) | Java and Nextflow |
| The shell in each step | Pasted as is. Only `${…}`, `$(…)` and `@{…}` mean anything to cgp. | A Python format string: every awk brace is doubled (`{{h=$0}}`). | A Groovy string: every `$` and `\` is escaped (`\$0`, `\\n`). |
| How you fan out over samples | A `for` loop over the sheet | Python code and `expand()` | Channel operators (`splitCsv`, `map`, `collect`) |
| See exactly what will run | `cgp -dr` prints every job's full script; `-explain` says why each job runs | `snakemake -n -p` prints the commands | Each task's script is written to `.command.sh` in its work directory when the task runs |
| Move to SLURM | `-r slurm`, or `cgp.runner = "slurm"` in your config | `--executor slurm` (an executor plugin) | `process.executor = "slurm"` in `nextflow.config` |
| While the jobs run | cgp submits every job with scheduler dependencies, then exits | A Snakemake process stays running and submits jobs as their inputs become ready (`--immediate-submit` can submit everything up front, with limits) | A Nextflow process stays running and submits tasks as their inputs become ready |
| Restart | Output older than inputs (like `make`), plus the ledger to reuse jobs still queued | Output older than inputs, plus code and parameter changes | `-resume` reuses cached task results from the work directory |
| A second, separate run that waits on jobs from the first | Yes, through the ledger ([page 3](03-align-then-call.md)) | No | No |

The differences that matter most day to day:

- **The shell stays shell.** You can copy a command from your terminal into a
  cgpipe rule unchanged, and copy it back out of `cgp -dr` to debug it.
- **Nothing to keep alive.** After `cgp -r slurm` returns, the scheduler has the
  whole pipeline. You can log out, and a later run (a restart, the next pipeline,
  one more sample) joins the jobs already in the queue instead of duplicating them.
- **One file to install.** There is no environment to build on the cluster before
  you can run anything.

Snakemake and Nextflow have more built in: large libraries of community
pipelines (nf-core, the Snakemake wrapper repository), cloud executors, automatic
retries, and conda environments per rule. For a longer and more balanced
comparison, including when another tool is a better fit, see
[Comparisons](../18-Comparisons.md).
