# Quickstart: cgpipe in 15 minutes

Five short pages take you from nothing to a variant-calling workflow that runs on
your laptop or a SLURM cluster. Along the way:

1. **[Your first pipeline](01-first-pipeline.md)**: two rules, run them, re-run
   them, and see exactly what cgp will execute.
2. **[Every sample at once](02-fan-out.md)**: read a sample sheet, run each
   sample, gather one cohort table.
3. **[Align, then call variants](03-align-then-call.md)**: two separate
   pipelines kept in step by the ledger, or composed into one workflow.
4. **[To the cluster](04-to-the-cluster.md)**: the same files, submitted to
   SLURM.
5. **[Compared with Snakemake and Nextflow](05-vs-snakemake-and-nextflow.md)**: the
   same pipeline in all three.

## Install

cgp is one static binary, with nothing else to install. Download the build for
your platform from the [Releases page](https://github.com/compgenlab/cgpipe/releases),
make it executable, and put it on your `PATH`:

```sh
chmod +x cgp-v0.1.0-linux-amd64
install cgp-v0.1.0-linux-amd64 ~/bin/cgp
cgp version
```

Or build it with Go: `go build -o ~/bin/cgp ./cmd/cgpipe`.

## The example data

Every page uses the files in [`examples/quickstart/`](../../examples/quickstart/):
three samples of short reads (`data/s1.fq`, `s2.fq`, `s3.fq`), a sample sheet
(`data/samples.tsv`), and an 80-base reference (`data/ref.fa`). The "tools" are a
few lines of `awk` each, so everything runs anywhere. The pipeline has the same
shape as a real one, so you can swap in `fastp`, `bwa` and `bcftools` without
changing anything else. For pipelines with real tools, see the
[Cookbook](../cookbook/).

```sh
cp -R examples/quickstart my-quickstart
cd my-quickstart
```

**Next → [Your first pipeline](01-first-pipeline.md)**
