# 4. To the cluster

Nothing in the pipelines so far is tied to the shell runner. To submit to SLURM
instead, add `-r slurm`:

```console
$ cgp -dr -r slurm align.cgp
# [dryrun.1] s1.trimmed.fq
#!/bin/bash
#SBATCH -Q
#SBATCH -J s1.trimmed.fq

set -eo pipefail
JOB_ID=$SLURM_JOB_ID



awk 'NR%4==1 {h=$0} NR%4==2 {s=$0; sub(/N+$/, "", s)}
NR%4==0 {if (length(s) >= 12) print h "\n" s "\n+\n" substr($0, 1, length(s))}' \
data/s1.fq > s1.trimmed.fq


# [dryrun.2] s1.aln.tsv
#!/bin/bash
#SBATCH -Q
#SBATCH -J s1.aln.tsv
#SBATCH -c 2
#SBATCH -n 1
#SBATCH --mem=1000
#SBATCH -d afterok:dryrun.1

set -eo pipefail
JOB_ID=$SLURM_JOB_ID


awk 'NR==FNR {if ($0 !~ /^>/) ref = ref $0; next}
FNR%4==1 {name = substr($0, 2)}
FNR%4==2 {p = index(ref, substr($0, 1, 8)); if (p) print name "\t" p "\t" $0}' \
data/ref.fa s1.trimmed.fq > s1.aln.tsv
…
```

Each step becomes one `sbatch` job, and each dependency becomes `-d afterok:`.
Under `-dr` the job ids are placeholders (`dryrun.1`); drop `-dr` to submit, and
cgp prints the real ids.

## Resources

The alignment rule asks for resources in a **directive block**: the lines before
`--` at the top of a body are cgpipe settings, and everything after is shell:

```
${s}.aln.tsv: ${s}.trimmed.fq ${ref} {{
    job.procs = 2
    job.mem = "1G"
    --
    awk '…' ${ref} ${s}.trimmed.fq > ${output}
}}
```

`job.procs` became `-c 2` and `job.mem` became `--mem=1000`. The same settings map
to SGE, PBS and BatchQ (`-r sge`, `-r pbs`, `-r batchq`). The full list (walltime,
queue, account, GPUs, containers…) is in
[Running Jobs](../08-Running_Jobs.md).

## Set it up once

Rather than typing `-r slurm` every time, put the runner and a ledger in your
config. `cgp doctor` reports which schedulers it can find on this machine and
recommends a setting; `cgp doctor --write` saves it when the choice is clear.

```
# ~/.cgp/config
cgp.runner = "slurm"
cgp.ledger = "/scratch/me/cgp.ledger"
```

cgp never picks a scheduler by itself at run time. The pipeline runs where your
config says.

## Running locally in parallel

The shell runner runs one step at a time. To run steps in parallel on one
machine, with CPU and memory limits respected, use
[BatchQ](https://github.com/compgen-io/batchq), a single-user job queue, with
`-r batchq`. It works with the same ledger, so restarts and separate runs behave
just as they do on a cluster.

**Next → [Compared with Snakemake and Nextflow](05-vs-snakemake-and-nextflow.md)**
