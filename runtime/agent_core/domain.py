"""Runtime domain model: runs, steps, events, and tool calls.

These dataclasses are the language the Agent Runtime speaks internally and
the shape it will serialize to the control plane. Every object carries an
identifier and timestamps so a run can be replayed, resumed, or audited from
its persisted event ledger.

The model intentionally stays dependency-free (standard library + dataclasses)
so it maps 1:1 to the JSON blobs the Go API will store, without dragging a
serialization framework into the runtime.

Conventions:

- All timestamps are UTC ISO-8601 strings (``datetime.isoformat()``).
- ``to_dict()``/``from_dict()`` round-trip every object.
- ``sequence`` on :class:`AgentEvent` is an increasing integer scoped to one
  run, so a client can resume with ``?after=<sequence>``.
"""

from __future__ import annotations

import enum
import uuid
from dataclasses import dataclass, field
from datetime import UTC, datetime
from typing import Any


def new_id() -> str:
    """A fresh identifier for runs, steps, and events."""
    return str(uuid.uuid4())


def utc_now() -> str:
    """Current UTC timestamp as an ISO-8601 string."""
    return datetime.now(UTC).isoformat()


class RunStatus(enum.StrEnum):
    """Lifecycle of a single Agent run (see design doc section 7)."""

    PENDING = "pending"
    PLANNING = "planning"
    RUNNING = "running"
    REVIEWING = "reviewing"
    COMPLETED = "completed"
    FAILED = "failed"
    CANCELLED = "cancelled"
    TIMEOUT = "timeout"
    WAITING_APPROVAL = "waiting_approval"


class StepStatus(enum.StrEnum):
    PENDING = "pending"
    RUNNING = "running"
    COMPLETED = "completed"
    FAILED = "failed"
    SKIPPED = "skipped"


class StepType(enum.StrEnum):
    """Kinds of work a step can represent (mirrors the plan schema)."""

    ANALYSIS = "analysis"
    EDIT = "edit"
    CHECK = "check"


class EventType(enum.StrEnum):
    """The structured event types emitted by a run.

    Every event is serializable, replayable from the ledger, and pushable
    over SSE. The set here matches design doc section 9.
    """

    RUN_CREATED = "run.created"
    RUN_STARTED = "run.started"
    PLAN_CREATED = "plan.created"
    ASSISTANT_MESSAGE = "assistant.message"
    STEP_STARTED = "step.started"
    STEP_COMPLETED = "step.completed"
    STEP_FAILED = "step.failed"
    TOOL_CALLED = "tool.called"
    TOOL_COMPLETED = "tool.completed"
    APPROVAL_REQUIRED = "approval.required"
    APPROVAL_APPROVED = "approval.approved"
    APPROVAL_REJECTED = "approval.rejected"
    CHECKPOINT_CREATED = "checkpoint.created"
    REVIEW_COMPLETED = "review.completed"
    RUN_COMPLETED = "run.completed"
    RUN_FAILED = "run.failed"
    RUN_CANCELLED = "run.cancelled"


class ToolStatus(enum.StrEnum):
    """Outcome of a single tool call."""

    OK = "ok"
    ERROR = "error"
    DENIED = "denied"


@dataclass(frozen=True)
class AgentRun:
    """One execution of a task. ``id`` is the remote-facing ``run_id``."""

    id: str = field(default_factory=new_id)
    task_id: str | None = None
    status: RunStatus = RunStatus.PENDING
    worker_id: str | None = None
    lease_until: str | None = None
    current_step_id: str | None = None
    created_at: str = field(default_factory=utc_now)
    started_at: str | None = None
    finished_at: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "task_id": self.task_id,
            "status": self.status.value,
            "worker_id": self.worker_id,
            "lease_until": self.lease_until,
            "current_step_id": self.current_step_id,
            "created_at": self.created_at,
            "started_at": self.started_at,
            "finished_at": self.finished_at,
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> AgentRun:
        return cls(
            id=data["id"],
            task_id=data.get("task_id"),
            status=RunStatus(data["status"]),
            worker_id=data.get("worker_id"),
            lease_until=data.get("lease_until"),
            current_step_id=data.get("current_step_id"),
            created_at=data.get("created_at", utc_now()),
            started_at=data.get("started_at"),
            finished_at=data.get("finished_at"),
        )


@dataclass(frozen=True)
class AgentStep:
    """A single unit of work within a run, with optional dependency edges."""

    id: str = field(default_factory=new_id)
    run_id: str | None = None
    parent_step_id: str | None = None
    title: str = ""
    type: StepType = StepType.ANALYSIS
    status: StepStatus = StepStatus.PENDING
    depends_on: tuple[str, ...] = ()
    attempt_count: int = 0
    input: dict[str, Any] = field(default_factory=dict)
    output: dict[str, Any] = field(default_factory=dict)
    created_at: str = field(default_factory=utc_now)
    started_at: str | None = None
    finished_at: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "run_id": self.run_id,
            "parent_step_id": self.parent_step_id,
            "title": self.title,
            "type": self.type.value,
            "status": self.status.value,
            "depends_on": list(self.depends_on),
            "attempt_count": self.attempt_count,
            "input": self.input,
            "output": self.output,
            "created_at": self.created_at,
            "started_at": self.started_at,
            "finished_at": self.finished_at,
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> AgentStep:
        return cls(
            id=data["id"],
            run_id=data.get("run_id"),
            parent_step_id=data.get("parent_step_id"),
            title=data.get("title", ""),
            type=StepType(data.get("type", StepType.ANALYSIS.value)),
            status=StepStatus(data.get("status", StepStatus.PENDING.value)),
            depends_on=tuple(data.get("depends_on", ())),
            attempt_count=data.get("attempt_count", 0),
            input=data.get("input", {}),
            output=data.get("output", {}),
            created_at=data.get("created_at", utc_now()),
            started_at=data.get("started_at"),
            finished_at=data.get("finished_at"),
        )


@dataclass(frozen=True)
class AgentEvent:
    """An append-only record in a run's event ledger.

    ``sequence`` is monotonically increasing within a single ``run_id``; a
    client replays by asking for ``sequence > N``.
    """

    id: str = field(default_factory=new_id)
    run_id: str = ""
    sequence: int = 0
    event_type: EventType = EventType.RUN_CREATED
    step_id: str | None = None
    payload: dict[str, Any] = field(default_factory=dict)
    created_at: str = field(default_factory=utc_now)

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "run_id": self.run_id,
            "sequence": self.sequence,
            "event_type": self.event_type.value,
            "step_id": self.step_id,
            "payload": self.payload,
            "created_at": self.created_at,
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> AgentEvent:
        return cls(
            id=data["id"],
            run_id=data.get("run_id", ""),
            sequence=data.get("sequence", 0),
            event_type=EventType(data.get("event_type", "run.created")),
            step_id=data.get("step_id"),
            payload=data.get("payload", {}),
            created_at=data.get("created_at", utc_now()),
        )


@dataclass(frozen=True)
class ToolCall:
    """A request to invoke a tool, carrying its idempotency coordinates."""

    id: str = field(default_factory=new_id)
    run_id: str = ""
    step_id: str | None = None
    tool_name: str = ""
    arguments: dict[str, Any] = field(default_factory=dict)
    attempt_count: int = 0
    created_at: str = field(default_factory=utc_now)

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "run_id": self.run_id,
            "step_id": self.step_id,
            "tool_name": self.tool_name,
            "arguments": self.arguments,
            "attempt_count": self.attempt_count,
            "created_at": self.created_at,
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> ToolCall:
        return cls(
            id=data["id"],
            run_id=data.get("run_id", ""),
            step_id=data.get("step_id"),
            tool_name=data.get("tool_name", ""),
            arguments=data.get("arguments", {}),
            attempt_count=data.get("attempt_count", 0),
            created_at=data.get("created_at", utc_now()),
        )


@dataclass(frozen=True)
class ToolCallResult:
    """The outcome of a :class:`ToolCall`."""

    call_id: str = ""
    status: ToolStatus = ToolStatus.OK
    output: Any = None
    error: str | None = None
    created_at: str = field(default_factory=utc_now)

    def to_dict(self) -> dict[str, Any]:
        return {
            "call_id": self.call_id,
            "status": self.status.value,
            "output": self.output,
            "error": self.error,
            "created_at": self.created_at,
        }

    @classmethod
    def from_dict(cls, data: dict[str, Any]) -> ToolCallResult:
        return cls(
            call_id=data.get("call_id", ""),
            status=ToolStatus(data.get("status", "ok")),
            output=data.get("output"),
            error=data.get("error"),
            created_at=data.get("created_at", utc_now()),
        )
