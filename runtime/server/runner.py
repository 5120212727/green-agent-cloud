"""Bridge the gRPC RunRequest to the agent loop and back to protobuf events.

The gRPC server needs three things that the local CLI gets for free from
``start.py``: a model provider, a tool registry, and a permission policy.
:mod:`runtime.server.runner` owns that wiring so the servicer stays a thin
transport. It turns one ``RunRequest`` into:

- a configured :class:`~agent.llm.Provider`,
- a tool :class:`~agent.tools.Environment` + registry scoped to the run's
  workspace,
- a :class:`~agent.permissions.Permissions` policy with human decisions,
- and an :class:`~runtime.agent_core.sink.EventSink` that funnels the run's
  structured :class:`~runtime.agent_core.domain.AgentEvent` records into
  protobuf ``RunEvent`` messages.

The public entry point is :func:`execute`, a generator that yields ``RunEvent``
protobuf messages until the run reaches a terminal state.
"""

from __future__ import annotations

import json
import logging
import queue
import threading
import uuid
from collections.abc import Callable, Iterator
from typing import Any

from agent.agent import AgentError, message_text, model_failure, run_agent
from agent.llm import Provider, create_provider
from agent.permissions import Decision, Permissions
from agent.tools import Environment, Tool, load_tools
from agent.workspace import Workspace
from runtime.agent_core.domain import AgentEvent, EventType
from runtime.agent_core.ledger import EventLedger
from runtime.agent_core.sink import EventSink
from runtime.executor import StepBudgetExceeded, StepResult, execute_workflow
from runtime.planner import Plan, PlanStep, parse_plan
from runtime.reviewer import Review, ReviewStatus, parse_review
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2 as pb

log = logging.getLogger("runtime.server.runner")

EVENT_BUFFER_SIZE = 64


class _StreamStopped(Exception):
    pass


class _SinkAdapter(EventSink):
    """Reserve space for one in-flight result, terminal and EOF."""

    def __init__(
        self, stopped: Callable[[], bool], disconnected: Callable[[], bool]
    ) -> None:
        self.events: queue.Queue[AgentEvent | None] = queue.Queue(
            EVENT_BUFFER_SIZE + 3
        )
        self.slots = threading.BoundedSemaphore(EVENT_BUFFER_SIZE)
        self.stopped = stopped
        self.disconnected = disconnected
        self.reserved_result: AgentEvent | None = None
        self.tool_gate: threading.Event | None = None
        self.decision: bool | None = None
        self.last_sequence = 0
        self.last_event: AgentEvent | None = None

    def take_decision(self) -> bool:
        decision, self.decision = self.decision, None
        if decision is None or self.stopped():
            raise _StreamStopped
        return decision

    def emit(self, event: AgentEvent) -> None:
        while not self.slots.acquire(timeout=0.05):
            if self.disconnected():
                raise _StreamStopped
            if self.stopped():
                # Tools run sequentially. Flush the current result before
                # unwinding; no further operation can start on this path.
                if event.event_type == EventType.TOOL_COMPLETED:
                    self.reserved_result = event
                    self.events.put_nowait(event)
                    self.last_sequence = event.sequence
                raise _StreamStopped
        self.events.put_nowait(event)
        self.last_sequence = event.sequence
        self.last_event = event
        if self.tool_gate is not None and event.event_type in {
            EventType.TOOL_CALLED,
            EventType.APPROVAL_REQUIRED,
        }:
            while not self.tool_gate.wait(0.05):
                if self.stopped():
                    raise _StreamStopped
            self.tool_gate.clear()
            if self.stopped():
                raise _StreamStopped


def _event_to_proto(event: AgentEvent) -> pb.RunEvent:
    """Map one domain ``AgentEvent`` to its protobuf ``RunEvent`` twin.

    The field names and semantics match ``AgentEvent.to_dict()`` exactly (see
    the proto contract); ``payload`` is the JSON object serialized to bytes.
    """
    payload = event.payload
    if event.event_type in {EventType.RUN_FAILED, EventType.STEP_FAILED}:
        errors = {
            "MODEL_REQUEST_FAILED": ("model_error", "Model request failed"),
            "REVIEW_FAILED": (
                "review_error",
                "Reviewer rejected the task result",
            ),
            "REVIEW_REVISION_EXHAUSTED": (
                "review_error",
                "Review revision limit reached",
            ),
            "STEP_BUDGET_EXHAUSTED": (
                "budget_error",
                "Run step budget exhausted",
            ),
            "RUNTIME_FAILED": ("runtime_error", "Runtime execution failed"),
        }
        code = payload.get("error_code")
        if not isinstance(code, str) or code not in errors:
            code = "RUNTIME_FAILED"
        category, message = errors[code]
        payload = {
            "error": message,
            "error_type": category,
            "error_code": code,
            "source": "runtime",
            "retryable": code == "MODEL_REQUEST_FAILED"
            and payload.get("retryable") is True,
        }
        if (
            event.event_type == EventType.STEP_FAILED
            and event.step_id
            and "plan_step_id" in event.payload
        ):
            payload.update(
                plan_step_id=event.payload["plan_step_id"],
                execution_step_id=event.step_id,
                attempt=event.payload["attempt"],
            )
    arguments = b""
    if event.event_type == EventType.APPROVAL_REQUIRED:
        payload = dict(payload)
        arguments = json.dumps(
            payload.pop("arguments"), ensure_ascii=False
        ).encode()
        payload["approval_id"] = event.id
    return pb.RunEvent(
        approval_arguments=arguments,
        event_id=event.id,
        run_id=event.run_id,
        sequence=event.sequence,
        event_type=event.event_type.value,
        step_id=event.step_id or "",
        payload=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        created_at=event.created_at,
    )


def _deny_prompt(description: str) -> Decision:
    log.warning(
        "approval required but run is non-interactive; denying: %s", description
    )
    return Decision.DENY


def execute(
    *,
    run_id: str,
    task_id: str,
    workspace: str,
    prompt: str,
    model: str,
    max_steps: int,
    provider: Provider,
    registry: dict[str, Tool],
    auto_approve: bool = False,
    stop: Callable[[], bool] | None = None,
    disconnected: Callable[[], bool] | None = None,
    worker_started: threading.Event | None = None,
    authorize: Callable[[str], None] | None = None,
    decide: Callable[[str], bool] | None = None,
    on_finished: Callable[[], None] | None = None,
    multi_agent: bool = False,
) -> Iterator[pb.RunEvent]:
    """Run one task and yield its events as protobuf ``RunEvent`` messages.

    Each run has a separate provider and registry. The sink captures
    events as they are emitted and each is
    converted to protobuf and yielded; the generator ends when the run
    reaches a terminal state or the loop raises. ``stop`` is polled before
    each step; returning True cancels the run (``run.cancelled`` is emitted).
    """
    if model:
        provider.model = model
    workspace_obj = Workspace(workspace)
    permissions = Permissions(
        workspace_obj,
        _deny_prompt,
        auto_approve=auto_approve,
    )

    closed = threading.Event()

    def detached() -> bool:
        return closed.is_set() or (disconnected is not None and disconnected())

    def stopped() -> bool:
        return detached() or (stop is not None and stop())

    sink = _SinkAdapter(stopped, detached)
    if decide is not None and authorize is None:
        raise ValueError("approval requires guarded tool admission")
    approval_result = sink.take_decision if decide is not None else None
    if authorize is not None:
        sink.tool_gate = threading.Event()
    # A synthetic terminal event does not consume a normal queue slot.
    tail: AgentEvent | None = None

    def run() -> None:
        nonlocal tail
        try:
            if multi_agent:
                _run_multi_agent(
                    prompt,
                    provider,
                    registry,
                    permissions,
                    run_id,
                    sink,
                    stopped,
                    max_steps or 30,
                    approval_result,
                )
            else:
                run_agent(
                    prompt,
                    provider=provider,
                    registry=registry,
                    permissions=permissions,
                    approval_result=approval_result,
                    max_steps=max_steps or 30,
                    run_id=run_id,
                    sink=sink,
                    stop=stopped,
                )
        except _StreamStopped:
            tail = AgentEvent(
                run_id=run_id,
                sequence=sink.last_sequence + 1,
                event_type=EventType.RUN_CANCELLED,
            )
        except BaseException as error:
            if sink.last_event is None or sink.last_event.event_type not in {
                EventType.RUN_COMPLETED,
                EventType.RUN_FAILED,
                EventType.RUN_CANCELLED,
            }:
                event_type = (
                    EventType.RUN_CANCELLED
                    if stopped()
                    else EventType.RUN_FAILED
                )
                tail = AgentEvent(
                    run_id=run_id,
                    sequence=sink.last_sequence + 1,
                    event_type=event_type,
                    payload=(
                        {}
                        if event_type == EventType.RUN_CANCELLED
                        else {"error": "Runtime execution failed"}
                    ),
                )
            if not isinstance(error, AgentError):
                failed = tail or sink.last_event
                log.exception(
                    "run %s event %s crashed",
                    run_id,
                    failed.id if failed else "unknown",
                )
        finally:
            if tail is not None:
                sink.events.put_nowait(tail)
            try:
                if on_finished is not None:
                    on_finished()
            finally:
                sink.events.put_nowait(None)

    worker = threading.Thread(
        target=run, name=f"agent-run-{run_id}", daemon=True
    )
    worker.start()
    if worker_started is not None:
        worker_started.set()
    try:
        while not detached():
            try:
                item = sink.events.get(timeout=0.1)
            except queue.Empty:
                # Release the RPC handler even if a tool is still blocked.
                continue
            if item is None:
                return
            if item is not tail and item is not sink.reserved_result:
                sink.slots.release()
            yield _event_to_proto(item)
            if (
                decide is not None
                and item.event_type == EventType.APPROVAL_REQUIRED
            ):
                sink.decision = decide(item.id)
                assert sink.tool_gate is not None
                sink.tool_gate.set()
            if (
                authorize is not None
                and item.event_type == EventType.TOOL_CALLED
            ):
                authorize(item.id)
                assert sink.tool_gate is not None
                sink.tool_gate.set()
    finally:
        closed.set()


class _WorkflowSink(EventSink):
    """Forward step events into the run ledger with one run-wide sequence."""

    _terminal = {
        EventType.RUN_CREATED,
        EventType.RUN_STARTED,
        EventType.RUN_COMPLETED,
        EventType.RUN_FAILED,
        EventType.RUN_CANCELLED,
        EventType.STEP_STARTED,
        EventType.STEP_COMPLETED,
        EventType.CHECKPOINT_CREATED,
    }

    def __init__(
        self,
        ledger: EventLedger,
        plan_step_id: str,
        execution_step_id: str,
        attempt: int,
    ) -> None:
        self.ledger = ledger
        self.attempt = attempt
        self.loops = 0
        self.failure: dict[str, Any] = {}
        self.plan_step_id = plan_step_id
        self.execution_step_id = execution_step_id
        self.tool_evidence: list[dict[str, Any]] = []

    def emit(self, event: AgentEvent) -> None:
        if event.event_type == EventType.STEP_STARTED:
            self.loops += 1
        if event.event_type == EventType.RUN_FAILED:
            self.failure = event.payload
        if event.event_type in self._terminal:
            return
        payload = dict(event.payload)
        payload.update(plan_step_id=self.plan_step_id, attempt=self.attempt)
        payload.setdefault("execution_step_id", self.execution_step_id)
        if event.event_type == EventType.TOOL_COMPLETED:
            self.tool_evidence.append(
                {
                    "name": payload.get("name"),
                    "status": payload.get("status"),
                    "result_preview": str(payload.get("preview", ""))[:512],
                }
            )
            del self.tool_evidence[:-8]
        self.ledger.emit(
            event.event_type, payload, step_id=self.execution_step_id
        )


def _response_text(
    provider: Provider,
    prompt: str,
    stop: Callable[[], bool],
    ledger: EventLedger,
) -> str:
    if stop():
        raise _StreamStopped
    messages = [
        {"role": "system", "content": "Return only the requested JSON object."},
        {"role": "user", "content": prompt},
    ]
    try:
        if isinstance(provider, Provider):
            response = provider.respond(messages, tools=[], stop=stop)
        else:
            response = provider.respond(messages, tools=[])
    except Exception as error:
        if stop():
            raise _StreamStopped from None
        ledger.emit(EventType.RUN_FAILED, model_failure(error))
        raise
    if stop():
        raise _StreamStopped
    choices = (
        response.get("choices", [])
        if isinstance(response, dict)
        else getattr(response, "choices", [])
    ) or []
    first = choices[0] if choices else None
    message = (
        first.get("message")
        if isinstance(first, dict)
        else getattr(first, "message", None)
    )
    text = message_text(message) if message is not None else ""
    if not text.strip():
        raise ValueError("agent returned an empty structured response")
    return text


def _run_multi_agent(
    prompt: str,
    provider: Provider,
    registry: dict[str, Tool],
    permissions: Permissions,
    run_id: str,
    sink: _SinkAdapter,
    stopped: Callable[[], bool],
    max_steps: int,
    approval_result: Callable[[], bool] | None,
) -> None:
    """Run Planner, dependency-ordered Executor steps, and Reviewer."""
    ledger = EventLedger(run_id, sinks=[sink])
    remaining = max_steps
    previous: dict[str, dict[str, Any]] = {}
    feedback: dict[str, Any] = {}
    ledger.emit(EventType.RUN_CREATED, {"run_id": run_id})
    ledger.emit(EventType.RUN_STARTED, {"task": prompt})
    plan = parse_plan(
        _response_text(
            provider,
            "Create a concise implementation plan for this task. Return JSON "
            "with goal and steps. Each step has id, title, type (analysis, "
            "edit, or check), and depends_on (step IDs). Keep it to at most "
            f"30 steps. Task:\n{prompt}",
            stopped,
            ledger,
        )
    )
    ledger.emit(EventType.PLAN_CREATED, {"plan": plan.to_dict()})

    def execute_step(
        step: PlanStep, inputs: dict[str, Any], attempt: int
    ) -> dict[str, Any]:
        if stopped():
            raise _StreamStopped
        nonlocal remaining
        if remaining <= 0:
            raise StepBudgetExceeded
        execution_step_id = str(uuid.uuid4())
        workflow_sink = _WorkflowSink(
            ledger, step.id, execution_step_id, attempt
        )
        ledger.emit(
            EventType.STEP_STARTED,
            {
                "plan_step_id": step.id,
                "execution_step_id": execution_step_id,
                "title": step.title,
                "type": step.type.value,
                "depends_on": list(step.depends_on),
                "attempt": attempt,
                "inputs": inputs,
            },
            step_id=execution_step_id,
        )
        review_json = json.dumps(
            {
                "attempt": attempt,
                "previous_result": previous.get(step.id),
                "review": feedback,
            },
            ensure_ascii=False,
            default=str,
        )
        dependency_json = json.dumps(inputs, ensure_ascii=False, default=str)
        task = (
            f"Overall task: {prompt}\n"
            f"Plan goal: {plan.goal}\n"
            f"Execute step {step.id}: {step.title}\n"
            f"Step type: {step.type.value}\n"
            "Review feedback and prior result context: "
            f"{review_json}\n"
            "Completed dependency outputs (JSON): "
            f"{dependency_json}\n"
            "Do only the work for this step. Report concrete results."
        )
        try:
            result = run_agent(
                task,
                provider=provider,
                registry=registry,
                permissions=permissions,
                approval_result=approval_result,
                max_steps=remaining,
                run_id=run_id,
                sink=workflow_sink,
                stop=stopped,
            )
        except BaseException:
            if stopped():
                raise _StreamStopped from None
            failure = workflow_sink.failure
            if failure.get("error") == "max steps exceeded":
                failure = {"error_code": "STEP_BUDGET_EXHAUSTED"}
            ledger.emit(
                EventType.STEP_FAILED,
                {**failure, "plan_step_id": step.id, "attempt": attempt},
                step_id=execution_step_id,
            )
            ledger.emit(EventType.RUN_FAILED, failure)
            raise
        remaining -= workflow_sink.loops
        ledger.emit(
            EventType.STEP_COMPLETED,
            {
                "plan_step_id": step.id,
                "execution_step_id": execution_step_id,
                "title": step.title,
                "attempt": attempt,
                "output": result.text,
                "tool_evidence": workflow_sink.tool_evidence,
            },
            step_id=execution_step_id,
        )
        ledger.checkpoint(
            execution_step_id,
            {
                "plan_step_id": step.id,
                "attempt": attempt,
                "execution_step_id": execution_step_id,
            },
        )
        previous[step.id] = {
            "text": result.text,
            "tool_evidence": workflow_sink.tool_evidence,
            "execution_step_id": execution_step_id,
            "attempt": attempt,
        }

        return previous[step.id]

    def review(
        plan: Plan, results: tuple[StepResult, ...], round_number: int
    ) -> Review:
        report = [
            {
                "id": result.step.id,
                "title": result.step.title,
                "output": result.output["text"],
                "tool_evidence": result.output.get("tool_evidence", [])
                if isinstance(result.output, dict)
                else [],
            }
            for result in results
        ]
        decision = parse_review(
            _response_text(
                provider,
                "Review whether the task is complete, changes are focused, and "
                "checks were actually run. Return JSON with status (approved, "
                "needs_revision, or failed), summary, and findings. For "
                "needs_revision, give findings with step_id, reason and "
                "suggestion for each logical step to rerun. "
                f"Task: {prompt}\n"
                f"Plan: {json.dumps(plan.to_dict(), ensure_ascii=False)}\n"
                "Step results: "
                f"{json.dumps(report, ensure_ascii=False, default=str)}",
                stopped,
                ledger,
            )
        )
        ledger.emit(
            EventType.REVIEW_COMPLETED,
            {**decision.to_dict(), "round": round_number},
        )
        feedback.update(decision.to_dict())
        return decision

    try:
        outcome = execute_workflow(plan, execute_step, review)
    except StepBudgetExceeded:
        ledger.emit(
            EventType.RUN_FAILED,
            {
                "error": "Run step budget exhausted",
                "error_code": "STEP_BUDGET_EXHAUSTED",
                "retryable": False,
            },
        )
        return
    final_payload = {
        "text": outcome.review.summary,
        "review": outcome.review.to_dict(),
        "plan": plan.to_dict(),
        "steps": [
            {
                "id": item.step.id,
                "output": item.output,
                "attempts": item.attempts,
            }
            for item in outcome.steps
        ],
        "review_rounds": outcome.review_rounds,
    }
    if outcome.review.status == ReviewStatus.APPROVED:
        ledger.emit(EventType.RUN_COMPLETED, final_payload)
    else:
        code = (
            "REVIEW_REVISION_EXHAUSTED"
            if outcome.review.status == ReviewStatus.NEEDS_REVISION
            else "REVIEW_FAILED"
        )
        ledger.emit(
            EventType.RUN_FAILED,
            {
                "error": outcome.review.summary,
                "error_code": code,
                "error_type": "review_error",
                "retryable": False,
            },
        )


def build_provider(model: str | None = None) -> Provider:
    """Create a provider, optionally overriding the configured model."""
    provider = create_provider(log=lambda text: log.warning(text))
    if model:
        provider.model = model
    return provider


def build_registry(workspace: str) -> dict[str, Tool]:
    """Load the tool registry scoped to a workspace root."""
    env = Environment(Workspace(workspace))
    return load_tools(env)
