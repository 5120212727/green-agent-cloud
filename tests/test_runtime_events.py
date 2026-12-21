"""Acceptance tests: the agent loop emits ordered, structured run events.

These cover the design doc's phase-1 acceptance criteria plus the follow-up
review fixes:

- a structured event for every tool call, with ``call_id``/``step_id``,
- monotonically increasing, run-scoped ``sequence``,
- run_id present on every event (auto-generated when omitted),
- ``run.created`` opens the ledger, ``run.completed`` closes a happy path,
- model/network failures emit ``run.failed``,
- the legacy dict ``on_event`` stream keeps working alongside it.
"""

from __future__ import annotations

import contextlib
from typing import Any

from agent.agent import AgentError, run_agent
from agent.tools import Tool
from runtime.agent_core.domain import EventType
from runtime.agent_core.sink import MemoryEventSink
from tests.conftest import AllowAll
from tests.test_agent import (
    FakeMessage,
    FakeProvider,
    make_tool,
    reply,
    tool_call,
)


def run_structured(
    provider: FakeProvider,
    registry: dict[str, Tool],
    *,
    run_id: str = "run-1",
    **kwargs: Any,
) -> tuple[Any, MemoryEventSink, list[dict]]:
    """Run the loop with a structured sink plus a legacy dict collector."""
    sink = MemoryEventSink()
    legacy: list[dict] = []
    result = run_agent(
        "do it",
        provider=provider,
        registry=registry,
        permissions=AllowAll(),
        instructions="SYS",
        run_id=run_id,
        sink=sink,
        on_event=legacy.append,
        **kwargs,
    )
    return result, sink, legacy


ECHO = make_tool("echo", lambda args: f"echo:{args.get('text', '')}")


class TestEventSequenceContinuity:
    def test_sequences_are_contiguous_from_run_start(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, sink, _legacy = run_structured(provider, {"echo": ECHO})
        assert sink.sequences == list(range(1, len(sink.events) + 1))

    def test_ledger_opens_with_run_created(self) -> None:
        provider = FakeProvider([reply(FakeMessage("done"))])
        _result, sink, _legacy = run_structured(provider, {})
        assert sink.events[0].event_type is EventType.RUN_CREATED

    def test_every_event_carries_run_id(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, sink, _legacy = run_structured(
            provider, {"echo": ECHO}, run_id="run-42"
        )
        assert all(event.run_id == "run-42" for event in sink.events)

    def test_run_id_is_auto_generated_when_omitted(self) -> None:
        provider = FakeProvider([reply(FakeMessage("done"))])
        sink = MemoryEventSink()
        run_agent(
            "do it",
            provider=provider,
            registry={},
            permissions=AllowAll(),
            instructions="SYS",
            sink=sink,
        )
        run_ids = {event.run_id for event in sink.events}
        assert run_ids and all(run_ids)

    def test_tool_call_produces_called_and_completed_with_call_id(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, sink, _legacy = run_structured(provider, {"echo": ECHO})
        called = sink.by_type(EventType.TOOL_CALLED)
        completed = sink.by_type(EventType.TOOL_COMPLETED)
        assert len(called) == 1
        assert len(completed) == 1
        assert called[0].payload["name"] == "echo"
        assert called[0].payload["call_id"] == "c1"
        assert completed[0].payload["status"] == "ok"
        # called and completed are pair-able via call_id
        assert completed[0].payload["call_id"] == called[0].payload["call_id"]

    def test_step_events_carry_step_id(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, sink, _legacy = run_structured(provider, {"echo": ECHO})
        started = sink.by_type(EventType.STEP_STARTED)
        completed = sink.by_type(EventType.STEP_COMPLETED)
        assert started
        assert completed
        assert started[0].step_id == completed[0].step_id

    def test_step_completed_and_checkpoint_are_emitted(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, sink, _legacy = run_structured(provider, {"echo": ECHO})
        assert sink.by_type(EventType.STEP_COMPLETED)
        assert sink.by_type(EventType.CHECKPOINT_CREATED)

    def test_completion_emits_run_completed(self) -> None:
        provider = FakeProvider([reply(FakeMessage("done"))])
        _result, sink, _legacy = run_structured(provider, {})
        assert sink.by_type(EventType.RUN_STARTED)
        assert sink.by_type(EventType.RUN_COMPLETED)
        kinds = [e.event_type for e in sink.events]
        assert kinds[0] is EventType.RUN_CREATED
        assert kinds[-1] is EventType.RUN_COMPLETED

    def test_assistant_reply_is_not_plan_created(self) -> None:
        provider = FakeProvider([reply(FakeMessage("here is the answer"))])
        _result, sink, _legacy = run_structured(provider, {})
        assert not sink.by_type(EventType.PLAN_CREATED)
        messages = sink.by_type(EventType.ASSISTANT_MESSAGE)
        assert len(messages) == 1
        assert messages[0].payload["text"] == "here is the answer"

    def test_legacy_dict_stream_is_preserved(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        _result, _sink, legacy = run_structured(provider, {"echo": ECHO})
        assert [e["type"] for e in legacy] == [
            "step",
            "tool",
            "result",
            "step",
            "assistant",
        ]

    def test_denied_tool_emits_approval_rejected(self) -> None:
        class Deny:
            def approve(self, tool: Tool, args: dict) -> bool:
                return False

        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        result = run_agent(
            "do it",
            provider=provider,
            registry={"echo": ECHO},
            permissions=Deny(),
            instructions="SYS",
            run_id="run-1",
            sink=(sink := MemoryEventSink()),
        )
        assert result.text == "done"
        assert sink.by_type(EventType.APPROVAL_REJECTED)


class TestStructuredFailureModes:
    def test_max_steps_exceeded_emits_run_failed(self) -> None:
        call = tool_call("c1", "echo", {})
        provider = FakeProvider([reply(FakeMessage(None, [call]))] * 3)
        sink = MemoryEventSink()
        with contextlib.suppress(AgentError):
            run_agent(
                "do it",
                provider=provider,
                registry={"echo": ECHO},
                permissions=AllowAll(),
                instructions="SYS",
                run_id="run-1",
                sink=sink,
                max_steps=2,
            )
        assert sink.by_type(EventType.RUN_FAILED)

    def test_user_stop_emits_run_cancelled(self) -> None:
        call = tool_call("c1", "echo", {})
        provider = FakeProvider([reply(FakeMessage(None, [call]))] * 3)
        polls = iter([False, True])
        sink = MemoryEventSink()
        with contextlib.suppress(AgentError):
            run_agent(
                "do it",
                provider=provider,
                registry={"echo": ECHO},
                permissions=AllowAll(),
                instructions="SYS",
                run_id="run-1",
                sink=sink,
                stop=lambda: next(polls),
            )
        assert sink.by_type(EventType.RUN_CANCELLED)

    def test_model_exception_emits_run_failed(self) -> None:
        class BoomProvider:
            model = "boom"

            def respond(self, messages: Any, tools: Any = None) -> Any:
                raise RuntimeError("network down")

        sink = MemoryEventSink()
        with contextlib.suppress(RuntimeError):
            run_agent(
                "do it",
                provider=BoomProvider(),
                registry={},
                permissions=AllowAll(),
                instructions="SYS",
                run_id="run-1",
                sink=sink,
            )
        failed = sink.by_type(EventType.RUN_FAILED)
        assert failed
        assert failed[0].payload["error_type"] == "RuntimeError"
