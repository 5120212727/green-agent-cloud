"""Runtime domain model: round-trips, identifiers, and status enums."""

from __future__ import annotations

from runtime.agent_core.domain import (
    AgentEvent,
    AgentRun,
    AgentStep,
    EventType,
    RunStatus,
    StepStatus,
    StepType,
    ToolCall,
    ToolCallResult,
    ToolStatus,
    new_id,
    utc_now,
)


class TestAgentRun:
    def test_defaults(self) -> None:
        run = AgentRun()
        assert run.id
        assert run.status is RunStatus.PENDING
        assert run.created_at
        assert run.started_at is None
        assert run.finished_at is None

    def test_round_trip(self) -> None:
        run = AgentRun(
            id="run-1",
            task_id="task-1",
            status=RunStatus.RUNNING,
            worker_id="w-1",
            lease_until="2026-01-01T00:00:00+00:00",
            current_step_id="step-2",
            started_at="2026-01-01T00:00:00+00:00",
        )
        assert AgentRun.from_dict(run.to_dict()) == run

    def test_status_serializes_as_string(self) -> None:
        assert AgentRun(status=RunStatus.COMPLETED).to_dict()["status"] == (
            "completed"
        )


class TestAgentStep:
    def test_round_trip_with_dependencies(self) -> None:
        step = AgentStep(
            id="step-2",
            run_id="run-1",
            parent_step_id="step-1",
            title="修改并发控制逻辑",
            type=StepType.EDIT,
            status=StepStatus.COMPLETED,
            depends_on=("step-1",),
            attempt_count=1,
            input={"goal": "fix"},
            output={"patch": "x"},
        )
        restored = AgentStep.from_dict(step.to_dict())
        assert restored == step
        assert restored.depends_on == ("step-1",)

    def test_step_type_values(self) -> None:
        assert StepType.ANALYSIS.value == "analysis"
        assert StepType.EDIT.value == "edit"
        assert StepType.CHECK.value == "check"


class TestAgentEvent:
    def test_round_trip(self) -> None:
        event = AgentEvent(
            id="e-1",
            run_id="run-1",
            sequence=5,
            event_type=EventType.TOOL_COMPLETED,
            step_id="step-1",
            payload={"status": "ok"},
        )
        assert AgentEvent.from_dict(event.to_dict()) == event

    def test_sequence_is_scoped_field(self) -> None:
        event = AgentEvent(run_id="run-1", sequence=0)
        assert event.sequence == 0


class TestToolCall:
    def test_round_trip(self) -> None:
        call = ToolCall(
            id="c-1",
            run_id="run-1",
            step_id="step-1",
            tool_name="edit",
            arguments={"path": "a.py"},
            attempt_count=2,
        )
        assert ToolCall.from_dict(call.to_dict()) == call

    def test_idempotency_coordinates_present(self) -> None:
        call = ToolCall(run_id="r", step_id="s", tool_name="t", attempt_count=1)
        data = call.to_dict()
        assert data["run_id"] == "r"
        assert data["step_id"] == "s"
        assert data["attempt_count"] == 1


class TestToolCallResult:
    def test_round_trip(self) -> None:
        result = ToolCallResult(
            call_id="c-1", status=ToolStatus.OK, output="done"
        )
        assert ToolCallResult.from_dict(result.to_dict()) == result

    def test_error_result(self) -> None:
        result = ToolCallResult(
            call_id="c-1", status=ToolStatus.ERROR, error="disk"
        )
        assert result.status is ToolStatus.ERROR
        assert result.error == "disk"


class TestHelpers:
    def test_new_id_is_unique(self) -> None:
        assert new_id() != new_id()

    def test_utc_now_is_iso_string(self) -> None:
        value = utc_now()
        assert isinstance(value, str)
        assert "T" in value
        assert "+00:00" in value or "Z" in value


class TestEnums:
    def test_run_status_terminal_values(self) -> None:
        assert RunStatus.COMPLETED.value == "completed"
        assert RunStatus.FAILED.value == "failed"
        assert RunStatus.CANCELLED.value == "cancelled"

    def test_event_type_coverage(self) -> None:
        # The first-version event set from the design doc (section 9) plus
        # ``assistant.message`` for plain model replies.
        expected = {
            "run.created",
            "run.started",
            "plan.created",
            "assistant.message",
            "step.started",
            "step.completed",
            "step.failed",
            "tool.called",
            "tool.completed",
            "approval.required",
            "approval.approved",
            "approval.rejected",
            "checkpoint.created",
            "review.completed",
            "run.completed",
            "run.failed",
            "run.cancelled",
        }
        assert {e.value for e in EventType} == expected
