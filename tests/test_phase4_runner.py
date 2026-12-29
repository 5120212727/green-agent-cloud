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
        self.prompts = []

    def respond(self, messages: Any, tools: Any = None) -> Any:
        self.calls += 1
        self.prompts.append(messages[-1]["content"])
        text = self.texts.pop(0)
        if isinstance(text, Exception):
            raise text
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
    import base64

    plan = json.dumps(
        {
            "goal": "use the tool",
            "steps": [{"id": "edit", "title": "use echo", "type": "edit"}],
        }
    )
    call = {
        "id": "call-1",
        "type": "function",
        "function": {
            "name": "echo",
            "arguments": '{"text":"private-path.txt"}',
        },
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
    echo = make_tool("echo", lambda args: f"echo:{args['text']}", True)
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
            decide=lambda _: True,
        )
    )
    called = [event for event in events if event.event_type == "tool.called"]
    completed = [
        event for event in events if event.event_type == "tool.completed"
    ]
    assert len(called) == len(completed) == len(approvals) == 1
    assert "echo:private-path.txt" in provider.prompts
    for event in events:
        assert b"private-path.txt" not in event.payload
        assert base64.b64encode(b"private-path.txt") not in event.payload
        if event.approval_arguments:
            assert (
                base64.b64encode(event.approval_arguments) not in event.payload
            )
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


PLAN = json.dumps(
    {
        "goal": "test",
        "steps": [{"id": "a", "title": "inspect", "type": "analysis"}],
    }
)
CALL = {
    "choices": [
        {
            "message": {
                "role": "assistant",
                "tool_calls": [
                    {
                        "id": "x",
                        "type": "function",
                        "function": {"name": "echo", "arguments": "{}"},
                    }
                ],
            }
        }
    ]
}
OK = '{"status":"approved","summary":"done"}'
REDO = json.dumps(
    {
        "status": "needs_revision",
        "summary": "redo",
        "findings": [
            {
                "step_id": "a",
                "reason": "bad-input",
                "suggestion": "change-input",
            }
        ],
    }
)


def workflow(provider, limit=3):
    return list(
        execute(
            run_id="test",
            task_id="t",
            workspace=".",
            prompt="test",
            model="fake",
            max_steps=limit,
            provider=provider,
            registry={"echo": make_tool("echo", lambda _: "tool-proof")},
            multi_agent=True,
        )
    )


def test_shared_loops():
    plan = json.loads(PLAN)
    plan["steps"].append(
        {"id": "b", "title": "verify", "type": "check", "depends_on": ["a"]}
    )
    provider = JsonQueueProvider(
        json.dumps(plan), CALL, "done", CALL, "over", OK
    )
    events = workflow(provider)
    assert provider.calls == 4
    assert (
        json.loads(events[-1].payload)["error_code"] == "STEP_BUDGET_EXHAUSTED"
    )
    assert events[-2].event_type == "step.failed"
    assert events[-2].step_id == events[-3].step_id
    assert json.loads(events[-2].payload)["plan_step_id"] == "b"
    assert (
        workflow(JsonQueueProvider(json.dumps(plan), CALL, "done", "last", OK))[
            -1
        ].event_type
        == "run.completed"
    )


def test_revision_input_and_budget():
    provider = JsonQueueProvider(
        PLAN, CALL, "old-output", REDO, CALL, "over", OK
    )
    events = workflow(provider)
    assert provider.calls == 5
    assert all(
        x in provider.prompts[4]
        for x in ("old-output", "tool-proof", "bad-input", "change-input")
    )
    assert (
        json.loads(events[-1].payload)["error_code"] == "STEP_BUDGET_EXHAUSTED"
    )
    starts = {
        e.step_id: json.loads(e.payload)
        for e in events
        if e.event_type == "step.started"
    }
    assert len(starts) == 2
    for event in events:
        if event.step_id:
            data = json.loads(event.payload)
            assert data["plan_step_id"] == "a"
            assert data["attempt"] == starts[event.step_id]["attempt"]
            assert data["execution_step_id"] == event.step_id


def test_model_timeout_in_each_role():
    for prefix in ([], [PLAN], [PLAN, "done"], [PLAN, CALL]):
        events = workflow(
            JsonQueueProvider(*prefix, TimeoutError("private-value"))
        )
        assert [e.event_type for e in events].count("run.failed") == 1
        assert events[-1].event_type == "run.failed"
        detail = json.loads(events[-1].payload)
        assert (
            detail["error_code"] == "MODEL_REQUEST_FAILED"
            and detail["retryable"]
        )
        assert all(b"private-value" not in e.payload for e in events)
