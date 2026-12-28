# Phase 4 Runtime foundation

Phase 4 adds the structured planning contract in `runtime/planner`, dependency
ordering and bounded review/revision orchestration in `runtime/executor`, and
the `approved` / `needs_revision` / `failed` review contract in
`runtime/reviewer`.

Plans are JSON objects with a non-empty `goal` and one to thirty steps. Each
step has a unique ID, a title, a `analysis`, `edit`, or `check` type, and
optional `depends_on` IDs. The planner rejects missing dependencies and cycles
before execution. The workflow runs dependencies first, passes completed
outputs to dependent steps, and applies a bounded review loop. Review findings
name step IDs to request targeted re-execution; absent or unknown IDs trigger a
full rerun so a review cannot silently approve work that was not repeated.

The remote gRPC Runner supports this workflow behind the `RUNTIME_MULTI_AGENT`
server setting. Set it to `1`, `true`, or `yes` to enable Planner, Executor,
and Reviewer for incoming runs. It remains off by default so deployments can
roll out the new provider call pattern deliberately. Existing tool authorization
still gates every `tool.called` event, and the workflow emits one continuous
run event sequence including the plan, steps, checkpoints, review, and report.
