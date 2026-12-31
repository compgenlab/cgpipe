# First run: submit align.cgp, recording its jobs (501-506) in the ledger.
CGP_ENV='cgp.ledger = "led"' CGP_TEST_JOBID_BASE=501 "$CGP" -r slurm align.cgp >/dev/null 2>&1 || true
