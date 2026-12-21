# Evaluation Guide

## Offline Demo

The repository includes deterministic cases in `evals/tasks.jsonl`. Run them
without an API key or network access:

```bash
python -m agent.eval evals/tasks.jsonl --demo --json
```

The command emits aggregate metrics and one result per case. A non-zero exit
code means at least one case failed, so it can be used in CI.

The report includes:

- `passed` and `total` case counts.
- `success_rate`.
- Total elapsed time.
- Total tool calls.
- Per-case error, step, tool-call, and duration fields.

## Custom Provider or Session

A custom experiment can provide a Python factory in `module:function` form:

```bash
python -m agent.eval evals/tasks.jsonl --factory my_eval:make_session --json
```

The factory is called once for each case and must return a configured
`Session`. Tests should use a fake provider when deterministic behavior is
required.

## What the Evaluation Does Not Prove

The offline demo validates the evaluation protocol and report generation; it
does not measure model quality. Real-provider evaluations should add cases for
file discovery, safe edits, approval refusal, test execution, and recovery from
malformed tool calls. Results should record the provider model, configuration,
case revision, and environment so comparisons remain reproducible.

## Recommended CI Gates

1. Run Ruff lint and format checks.
2. Run the offline pytest suite.
3. Run the built-in evaluation demo and require exit code zero.
4. Run provider integration tests only in an environment with explicitly
   configured credentials.
5. Keep platform-specific Windows symlink and process-tree checks separate from
   provider-independent quality gates.
