# Quickstart example

The pipelines from the [Quickstart](../../docs/quickstart/). The tools are small
`awk` programs, so they run anywhere; the pipeline shape is the same as a real
fastp / bwa / bcftools workflow.

| File | Quickstart page | Run |
|------|-----------------|-----|
| `first.cgp` | [1. Your first pipeline](../../docs/quickstart/01-first-pipeline.md) | `cgp first.cgp \| bash` |
| `qc.cgp` | [2. Every sample at once](../../docs/quickstart/02-fan-out.md) | `cgp qc.cgp \| bash` |
| `align.cgp`, `varcall.cgp` | [3. Align, then call variants](../../docs/quickstart/03-align-then-call.md) | `cgp align.cgp \| bash && cgp varcall.cgp \| bash` |
| `wgs.cgp` | [3. Align, then call variants](../../docs/quickstart/03-align-then-call.md) | `cgp wgs.cgp \| bash` |

`data/` holds three samples of 20-base reads, a sample sheet and an 80-base
reference. The reads carry known variants (T→C at position 41 in s1 and s3, and at
63 in s3), which `examples/check.sh` checks the caller finds.
