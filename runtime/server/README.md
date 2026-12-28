# Python Agent Runtime — gRPC Server

The remote, schedulable side of Green Agent Cloud. This package exposes the
`agentruntime.v1.AgentRuntime` service from `proto/agent_runtime.proto`, so the
Go control plane (`server/`) can start a run and stream its structured events
back over gRPC.

## What it does

- **`ExecuteRun`** (server streaming): starts a run for a prompt in a
  workspace and streams `RunEvent` messages until the run reaches a terminal
  state (`run.completed` / `run.failed` / `run.cancelled`), then closes with
  OK.
- **`CancelRun`** (unary): sets a per-run cancellation flag; the run loop
  polls it between steps and emits `run.cancelled`. Cancelling an unknown run
  is not an error (`accepted=false`).

The run itself is the same agent loop the CLI uses (`agent.agent.run_agent`),
wired through `runtime.agent_core` so every event is a structured, sequenced
record. The server reuses `config.py` at the repo root for model credentials,
exactly like `start.py`.

## Layout

```text
runtime/server/
  __main__.py        entry point: python -m runtime.server
  config.py          env-driven config (listen addr, workers, auto-approve)
  service.py         the gRPC AgentRuntime servicer + in-flight run registry
  runner.py          bridges RunRequest -> run_agent -> protobuf RunEvent
  gen/               generated gRPC stubs (agentruntime/v1, checked in)
```

## Run

```bash
# 1. configure model credentials (same file the CLI uses)
#    config.py -> API_KEY / BASE_URL / MODEL

# 2. start the runtime
python -m runtime.server
# -> listening on localhost:50051 (override with RUNTIME_LISTEN_ADDR)
```

Environment variables (see `runtime/server/config.py`):

| Variable               | Default          | Meaning                          |
|------------------------|------------------|----------------------------------|
| `RUNTIME_LISTEN_ADDR`  | `localhost:50051`| gRPC listen address              |
| `RUNTIME_AUTO_APPROVE` | unset            | `1`/`true`/`yes` auto-approves   |
| `RUNTIME_MULTI_AGENT` | unset | `1`/`true`/`yes` enables Planner, dependency-ordered Executor steps, and Reviewer |
| `RUNTIME_MAX_WORKERS`  | `16`             | gRPC thread pool size |
| `RUNTIME_MAX_RUNS` | `min(8, workers - 1)` | concurrent Agent executions, including those still running after disconnect |
| `RUNTIME_MAX_STREAMS` | `min(8, workers - 1)` | concurrent ExecuteRun streams, including those draining buffered events |

Both limits must be positive and below `RUNTIME_MAX_WORKERS`. Exceeding
either limit returns `RESOURCE_EXHAUSTED` immediately. The stream limit
reserves at least one RPC worker for `CancelRun` even with slow readers.

> Remote runs are non-interactive: anything the permission policy cannot
> resolve locally (e.g. a dangerous command, or a write outside a git
> workspace) is **denied** rather than prompting. Set `RUNTIME_AUTO_APPROVE=1`
> to auto-approve recoverable actions, matching the CLI's `--yes`.

## Contract

The wire format is defined once in `proto/agent_runtime.proto`. Regenerate the
Python stubs after changing it:

```bash
python runtime/server/gen/generate.py
```

The generated files are committed, so neither the Runtime nor its tests need a
protoc toolchain at import time.

## Phase 4 multi-agent runs

Set `RUNTIME_MULTI_AGENT=1` to enable the structured Planner, Executor, and
Reviewer workflow. The Runtime asks the model for a JSON plan, validates its
step dependency graph, executes steps in dependency order, and asks the
Reviewer to approve or request targeted step reruns (up to two review rounds).
The event stream includes `plan.created`, step start/completion/failure,
`checkpoint.created`, `review.completed`, and the final review report in
`run.completed`. Tool execution continues through the existing authorization
gate. The setting is off by default for staged rollout; unset it to retain the
single-agent execution loop.
