# Seed the ledger: submit only a.bam, recorded as job 501 (still active). A
# distinct id range keeps the seeded job apart from this run's submissions.
CGP_TEST_JOBID_BASE=501 "$CGP" -r slurm reuse-postsubmit.cgp a.bam >/dev/null 2>&1 || true
