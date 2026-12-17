# Seed the ledger: the call array is recorded as job 501 (tasks 501_1..3), the
# filt array as 502. Only 501_1 and 501_2 have a canned status response (.responses/),
# so they are the ones still active on the run under test.
touch aligned.bam
CGP_TEST_JOBID_BASE=501 "$CGP" -r slurm array-reuse-aftercorr.cgp >/dev/null 2>&1 || true
