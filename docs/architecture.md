# Green Agent Cloud Architecture

## Overview

Green Agent Cloud is organized around one explicit loop, plus a runtime domain
model that makes that loop observable by a remote control plane:

```text
user task
  -> Session
  -> Agent Loop
  -> Provider (OpenAI-compatible HTTP)
  -> tool call validation
  -> permission decision
  -> tool execution
  -> tool result appended to history
  -> final answer and Outcome
```

The model provider is an adapter boundary. The runtime does not depend on the
OpenAI Python SDK; `agent/llm.py` sends the Chat Completions JSON protocol with
Python's standard library HTTP client. This keeps the core installable without
third-party runtime dependencies and makes the provider behavior testable with
local fakes.

## Runtime Domain Model

The `runtime/` package is the foundation for the remote platform (phase 2+).
It introduces a structured, serializable event contract that decouples the
agent loop from any particular frontend or persistence layer, so the same run
can be consumed by the local CLI and by a Go API + worker backend.

Key pieces under `runtime/agent_core/`:

- `domain.py` — dataclass domain objects, all with an ID and UTC timestamp
  and JSON round-trip support:
  - `AgentRun` — one execution of a task (`run_id`, lifecycle status).
  - `AgentStep` — a single model/tool round trip (`step_id`, `run_id`, status).
  - `AgentEvent` — the structured event envelope with the fixed shape:
    `event_id`, `run_id`, `sequence`, `event_type`, `step_id`, `payload`,
    `created_at`.
  - `ToolCall` / `ToolCallResult` — one tool invocation and its outcome
    (`call_id`, `attempt_count`, `status`).
  - `EventType` — the event vocabulary (`run.created`, `run.started`,
    `step.started`, `step.completed`, `tool.called`, `tool.completed`,
    `approval.*`, `checkpoint.created`, `run.completed`, `run.failed`,
    `run.cancelled`, ...).
- `sink.py` — the `EventSink` protocol plus two implementations:
  `ConsoleEventSink` (one compact line per event) and `MemoryEventSink`
  (in-memory list, for tests and replay).
- `ledger.py` — `EventLedger`, which assigns a monotonically increasing,
  run-scoped `sequence`, fans each event out to every sink, and records
  checkpoints (`checkpoint.created`).

`run_agent()` in `agent/agent.py` now accepts optional `run_id` and `sink`
parameters. When provided, it runs an `EventLedger` alongside the legacy
`on_event` dict stream, so the local frontends keep working unchanged while a
structured event stream is produced with the following guarantees:

- every run has a unique `run_id` (auto-generated UUID when not supplied);
- every event carries `run_id` and an increasing `sequence`;
- tool calls are paired with their results via `call_id`;
- each step emits `step.started` and `step.completed`;
- model/provider exceptions emit `run.failed` with `error_type`;
- a checkpoint event is emitted after each step.

### Lifecycle event ordering

A successful single-step run emits, in order:

```text
run.created -> run.started -> step.started -> (tool.called -> tool.completed)*
  -> checkpoint.created -> step.completed -> run.completed
```

A failure (model error, max steps, or user stop) ends with `run.failed` or
`run.cancelled` instead of `run.completed`.

## Main Components

- `start.py`: configuration and application entry point.
- `cli.py` / `tui.py`: command-line and optional Textual frontends.
- `agent/llm.py`: OpenAI-compatible requests, retries, status handling, and
  model fallback.
- `agent/agent.py`: bounded model/tool loop and tool-call protocol handling.
- `agent/session.py`: per-task history, outcomes, persistence integration, and
  context preparation.
- `agent/context.py`: character budgeting and lossless tool-call grouping during
  compaction.
- `agent/store.py`: SQLite session, message, and outcome persistence.
- `agent/rules.py`: advisory `AGENTS.md` loading from the workspace hierarchy.
- `agent/tools.py`: tool discovery and registry construction.
- `agent/permissions.py`: approval policy before side-effecting tools run.
- `agent/workspace.py`: path resolution and workspace containment checks.
- `agent/command.py`: subprocess execution and platform-specific termination.
- `agent/eval.py`: deterministic evaluation runner and JSON report output.
- `runtime/agent_core/domain.py`: domain objects and the event vocabulary.
- `runtime/agent_core/sink.py`: the `EventSink` protocol and its implementations.
- `runtime/agent_core/ledger.py`: sequence assignment, event fan-out, checkpoints.
- `runtime/{providers,tools,planner,executor,reviewer}/`: phase 2+ placeholders.

## Remote Control Plane (gRPC)

Phase 2+ introduces a Go control plane that drives the Runtime over gRPC
server streaming. The contract lives in `proto/agent_runtime.proto` (see
`proto/README.md`):

```text
Go API (client)
   │  AgentRuntime.ExecuteRun(RunRequest) -> stream RunEvent
   ▼
Python Agent Runtime (server)
   │  streams AgentEvent records
   ▼
RunEvent = {event_id, run_id, sequence, event_type, step_id, payload, created_at}
```

- `RunRequest` carries `run_id`, `task_id`, `workspace`, `prompt`, `model`,
  and `max_steps`; the control plane generates `run_id` so it can correlate
  persisted records with the stream before the Runtime has seen it.
- `RunEvent` fields mirror `AgentEvent.to_dict()` exactly, so the JSON blobs
  the Go side persists and the protobuf on the wire describe the same record.
- The Runtime owns the full run lifecycle; the control plane forwards and
  persists events rather than synthesizing lifecycle events itself.
- Cancellation is best-effort via `CancelRun`, surfacing as a `run.cancelled`
  event on the stream.

### Python server (`runtime/server/`)

The Runtime's gRPC server implements the contract and bridges it to the same
agent loop the CLI drives (`agent.agent.run_agent`):

- `runner.py` — turns a `RunRequest` into a provider + tool registry + a
  non-interactive permission policy, runs the loop with an `EventSink` that
  captures structured events, and yields them as protobuf `RunEvent`s.
- `service.py` — the `AgentRuntimeService` servicer: `ExecuteRun` streams the
  run's events and `CancelRun` sets a per-run flag that the loop polls via its
  `stop` callback. It keeps an in-flight run registry and shares one provider
  across runs.
- `gen/` — the generated gRPC stubs (checked in; regenerate with
  `runtime/server/gen/generate.py`).

Start it with `python -m runtime.server` (default `localhost:50051`, model
credentials from `config.py`). Remote runs are non-interactive, so anything
the permission policy cannot resolve locally is denied rather than prompting.

## Request Lifecycle

1. A frontend creates or resumes a `Session`.
2. The session loads project rules and prepares a bounded message history.
3. The provider receives the system instructions, conversation, and tool
   schemas.
4. If the model returns a tool call, the registry validates its name and
   arguments.
5. The permission layer decides whether execution is allowed or requires user
   approval.
6. The tool executes inside its documented boundary and returns a structured
   result to the loop.
7. The loop repeats until a final assistant message, stop request, or maximum
   step count is reached.
8. The session records an `Outcome` and optionally persists the run in SQLite.

## Extension Points

A provider only needs to implement the runtime response contract. A tool is
added by placing its schema and implementation under `tools/<name>/`. A custom
evaluation can inject a `module:function` session factory, while the built-in
demo uses a deterministic provider with no network access.

The design keeps side effects behind tools and approval checks, keeps model
transport behind one adapter, and keeps session state independent of the UI.
