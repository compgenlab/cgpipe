# 3. Align, then call variants

Bigger analyses are usually several steps that get run, and rerun, separately:
align once, then call variants with different settings. In cgpipe each step can
be its own complete pipeline file, and the **ledger** keeps them in step.

- [`align.cgp`](../../examples/quickstart/align.cgp) trims each sample and aligns
  it to the reference, making `s1.aln.tsv`, `s2.aln.tsv` and `s3.aln.tsv`.
- [`varcall.cgp`](../../examples/quickstart/varcall.cgp) calls variants from those
  alignments and gathers `cohort.vcf.tsv`.

Neither file mentions the other. `varcall.cgp` just names the files it reads:

```
for row in open(samples).read_tsv() {
    s = row["sample"]
    vcfs += s + ".vcf.tsv"

    ${s}.vcf.tsv: ${s}.aln.tsv ${ref} {{
        …pile up the bases, report positions where 2+ reads disagree…
    }}
}
```

Run them one after the other:

```console
$ cgp align.cgp | bash
$ cgp varcall.cgp | bash
$ cat cohort.vcf.tsv
sample	chrom	pos	ref	alt	depth	alt_reads
s1	chr1	41	T	C	4	4
s3	chr1	41	T	C	4	4
s3	chr1	63	T	C	4	4
```

These are the variants planted in the test reads: T→C at position 41 in s1 and
s3, another at 63 in s3, and none in s2.

## On a cluster: the ledger keeps separate runs in step

On a cluster you don't wait for one pipeline to finish before submitting the
next. With a **ledger** (a directory where cgp records which job is producing
which file), you submit `align.cgp`, and then submit `varcall.cgp` straight away
while the alignment jobs are still queued:

```
# ~/.cgp/config (set once)
cgp.ledger = "/scratch/me/cgp.ledger"
```

```console
$ cgp -r slurm align.cgp
501
502
…
506
$ cgp -r slurm varcall.cgp
1001
1002
1003
1004
```

`varcall.cgp` has no rule for `s1.aln.tsv`, and the file doesn't exist yet. So cgp
asks the ledger who is producing it, finds job 502 still queued, and makes the
calling job wait for it:

```
#SBATCH -J s1.vcf.tsv
#SBATCH -d afterok:502
```

`s2.vcf.tsv` waits on 504 and `s3.vcf.tsv` on 506. The cohort gather waits on all
three calling jobs.

Both `cgp` commands exit as soon as their jobs are submitted. Nothing has to stay
running while the jobs run: the dependencies live in the scheduler.

The same check protects restarts. Run `align.cgp` again while its jobs are still
queued, and nothing is submitted twice:

```console
$ cgp -r slurm align.cgp
# reuse: s1.trimmed.fq already owned by active job 501
# reuse: s1.aln.tsv already owned by active job 502
…
# reuse: s3.aln.tsv already owned by active job 506
```

(These outputs are checked on every build by the fixtures
`tests/runners/slurm/quickstart-separate-runs` and `quickstart-rerun-reuses`,
which run these exact files against a mock SLURM.)

## Or compose them into one workflow

When you do want one command, [`wgs.cgp`](../../examples/quickstart/wgs.cgp) runs
both pipelines in order, unchanged:

```
samples ?= "data/samples.tsv"

stage align align.cgp   --samples ${samples}
stage call  varcall.cgp --samples ${samples}
```

```console
$ cgp -explain wgs.cgp
== stage align (align.cgp)
run s1.trimmed.fq
    why: output s1.trimmed.fq is missing
…
6 jobs to run
== stage call (varcall.cgp)
run s1.vcf.tsv
    why: input s1.aln.tsv will be produced by stage align
…
4 jobs to run
```

A stage can also hand values to later stages with `export`. See
[Workflows](../12-Workflows.md).

## How this compares

Snakemake (`include:`, `module`) and Nextflow (`include { … } from`,
subworkflows) can also split a pipeline across files. In both, the files are
combined into **one** dependency graph, run by one controlling process that
stays alive for the whole run. What cgpipe adds is a second, *independent* run
that safely depends on jobs a first run left in the queue: a different script, a
restart, or a rerun with one more sample.

**Next → [To the cluster](04-to-the-cluster.md)**
