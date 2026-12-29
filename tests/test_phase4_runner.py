from __future__ import annotations

import json
from typing import Any

from runtime.server.runner import execute
from tests.test_agent import make_tool


class JsonQueueProvider:
    model = "fake"

    def __init__(self, *texts: Any) -> None:
        self.texts = list(texts)
        self.calls = 0

    def respond(self, messages: Any, tools: Any = None) -> Any:
        self.calls += 1
        text = self.texts.pop(0)
        if isinstance(text, dict):
            return text
        return {
            "choices": [{"message": {"role": "assistant", "content": text}}]
        }


def test_multi_agent_runner_streams_plan_steps_review_and_terminal() -> None:
    provider = JsonQueueProvider(
        json.dumps(
            {
                "goal": "inspect, edit, and check",
                "steps": [
                    {
                        "id": "inspect",
                        "title": "inspect project",
                        "type": "analysis",
                    },
                    {
                        "id": "edit",
                        "title": "make the change",
                        "type": "edit",
                        "depends_on": ["inspect"],
                    },
                    {
                        "id": "check",
                        "title": "run checks",
                        "type": "check",
                        "depends_on": ["edit"],
                    },
                ],
            }
        ),
        "inspected files and identified relevant paths",
        "made the requested change",
        "checks passed",
        json.dumps(
            {
                "status": "approved",
                "summary": "Task completed and checks passed",
                "findings": [],
            }
        ),
    )
    events = list(
        execute(
            run_id="phase4-run",
            task_id="task-1",
            workspace=".",
            prompt="inspect and check",
            model="fake",
            max_steps=5,
            provider=provider,  # type: ignore[arg-type]
            registry={},
            multi_agent=True,
        )
    )
    kinds = [event.event_type for event in events]
    assert kinds[0] == "run.created"
    assert "plan.created" in kinds
    assert kinds.count("step.started") == 3
    assert kinds.count("step.completed") == 3
    assert "review.completed" in kinds
    assert kinds[-1] == "run.completed"
    assert [event.sequence for event in events] == list(
        range(1, len(events) + 1)
    )
    assert {
        json.loads(event.payload)["plan_step_id"]
        for event in events
        if event.event_type == "step.completed"
    } == {"inspect", "edit", "check"}
    assert provider.calls == 5


def test_multi_agent_tool_events_remain_authorization_gated() -> None:
    plan = json.dumps(
        {
            "goal": "use the tool",
            "steps": [{"id": "edit", "title": "use echo", "type": "edit"}],
        }
    )
    call = {
        "id": "call-1",
        "type": "function",
        "function": {"name": "echo", "arguments": '{"text":"hello"}'},
    }
    provider = JsonQueueProvider(
        plan,
        {
            "choices": [
                {
                    "message": {
                        "role": "assistant",
                        "content": None,
                        "tool_calls": [call],
                    }
                }
            ]
        },
        "tool finished",
        json.dumps(
            {"status": "approved", "summary": "verified", "findings": []}
        ),
    )
    approvals: list[str] = []
    echo = make_tool("echo", lambda args: f"echo:{args['text']}")
    events = list(
        execute(
            run_id="phase4-tool",
            task_id="task-tool",
            workspace=".",
            prompt="use echo",
            model="fake",
            max_steps=5,
            provider=provider,  # type: ignore[arg-type]
            registry={"echo": echo},
            multi_agent=True,
            authorize=approvals.append,
        )
    )
    called = [event for event in events if event.event_type == "tool.called"]
    completed = [
        event for event in events if event.event_type == "tool.completed"
    ]
    assert len(called) == len(completed) == len(approvals) == 1
    assert approvals == [called[0].event_id]
    assert events[-1].event_type == "run.completed"


def test_multi_agent_failed_review_fails_the_run() -> None:
    provider = JsonQueueProvider(
        json.dumps(
            {
                "goal": "inspect",
                "steps": [
                    {"id": "inspect", "title": "inspect", "type": "analysis"}
                ],
            }
        ),
        "inspected but incomplete",
        json.dumps(
            {
                "status": "failed",
                "summary": "required evidence is missing",
                "findings": ["inspect"],
            }
        ),
    )
    events = list(
        execute(
            run_id="phase4-review-failed",
            task_id="task-review-failed",
            workspace=".",
            prompt="inspect",
            model="fake",
            max_steps=5,
            provider=provider,  # type: ignore[arg-type]
            registry={},
            multi_agent=True,
        )
    )
    assert events[-1].event_type == "run.failed"
    assert any(event.event_type == "review.completed" for event in events)


def test_multi_agent_revision_limit_emits_failed_run() -> None:
    provider = JsonQueueProvider(
        json.dumps(
            {
                "goal": "work",
                "steps": [{"id": "edit", "title": "edit", "type": "edit"}],
            }
        ),
        "first",
        json.dumps(
            {"status": "needs_revision", "summary": "fix", "findings": ["edit"]}
        ),
        "second",
        json.dumps(
            {
                "status": "needs_revision",
                "summary": "still broken",
                "findings": ["edit"],
            }
        ),
        "third",
        json.dumps(
            {
                "status": "needs_revision",
                "summary": "exhausted",
                "findings": ["edit"],
            }
        ),
    )
    events = list(
        execute(
            run_id="phase4-exhausted",
            task_id="t",
            workspace=".",
            prompt="work",
            model="fake",
            max_steps=5,
            provider=provider,
            registry={},
            multi_agent=True,
        )
    )
    assert events[-1].event_type == "run.failed"
    assert (
        json.loads(events[-1].payload)["error_code"]
        == "REVIEW_REVISION_EXHAUSTED"
    )


def test_multi_agent_runner_reexecutes_reviewed_step() -> None:
    provider = JsonQueueProvider(
        json.dumps(
            {
                "goal": "make and verify",
                "steps": [
                    {"id": "edit", "title": "make change", "type": "edit"},
                    {
                        "id": "check",
                        "title": "run checks",
                        "type": "check",
                        "depends_on": ["edit"],
                    },
                ],
            }
        ),
        "first edit result",
        "first check result",
        json.dumps(
            {
                "status": "needs_revision",
                "summary": "rerun check",
                "findings": ["check"],
            }
        ),
        "second check result",
        json.dumps(
            {"status": "approved", "summary": "verified", "findings": []}
        ),
    )
    events = list(
        execute(
            run_id="phase4-review",
            task_id="task-2",
            workspace=".",
            prompt="make and verify",
            model="fake",
            max_steps=5,
            provider=provider,  # type: ignore[arg-type]
            registry={},
            multi_agent=True,
        )
    )
    completed = [
        event for event in events if event.event_type == "step.completed"
    ]
    assert [
        json.loads(event.payload)["plan_step_id"] for event in completed
    ] == ["edit", "check", "check"]
    assert events[-1].event_type == "run.completed"
    assert provider.calls == 6
