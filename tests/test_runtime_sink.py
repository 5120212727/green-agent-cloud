"""Event sinks and the event ledger: sequencing, fan-out, checkpoints."""

from __future__ import annotations

from runtime.agent_core.domain import AgentEvent, EventType
from runtime.agent_core.ledger import EventLedger, new_ledger
from runtime.agent_core.sink import (
    ConsoleEventSink,
    EventSink,
    MemoryEventSink,
)


class TestMemoryEventSink:
    def test_collects_events_in_order(self) -> None:
        sink = MemoryEventSink()
        sink.emit(AgentEvent(run_id="r", sequence=1))
        sink.emit(AgentEvent(run_id="r", sequence=2))
        assert sink.sequences == [1, 2]

    def test_by_type_filters(self) -> None:
        sink = MemoryEventSink()
        sink.emit(
            AgentEvent(run_id="r", sequence=1, event_type=EventType.TOOL_CALLED)
        )
        sink.emit(
            AgentEvent(
                run_id="r", sequence=2, event_type=EventType.RUN_COMPLETED
            )
        )
        assert len(sink.by_type(EventType.TOOL_CALLED)) == 1
        assert sink.by_type(EventType.TOOL_CALLED)[0].sequence == 1


class TestConsoleEventSink:
    def test_emits_without_raising(self) -> None:
        lines: list[str] = []
        sink = ConsoleEventSink(out=lines.append)
        sink.emit(
            AgentEvent(
                run_id="run-123456",
                sequence=1,
                event_type=EventType.TOOL_CALLED,
                payload={"name": "read", "args": {"path": "a.py"}},
            )
        )
        assert lines
        assert "read" in lines[0]

    def test_is_an_event_sink(self) -> None:
        assert isinstance(ConsoleEventSink(), EventSink)


class TestEventLedger:
    def test_assigns_monotonic_sequences(self) -> None:
        sink = MemoryEventSink()
        ledger = EventLedger("r", sinks=[sink])
        ledger.emit(EventType.RUN_STARTED)
        ledger.emit(EventType.TOOL_CALLED, {"name": "read"})
        ledger.emit(EventType.RUN_COMPLETED)
        assert sink.sequences == [1, 2, 3]

    def test_sequences_are_scoped_per_run(self) -> None:
        first = EventLedger("run-a")
        second = EventLedger("run-b")
        first.emit(EventType.RUN_STARTED)
        second.emit(EventType.RUN_STARTED)
        second.emit(EventType.RUN_COMPLETED)
        assert first.sequence == 1
        assert second.sequence == 2

    def test_checkpoint_records_step_boundary(self) -> None:
        sink = MemoryEventSink()
        ledger = EventLedger("r", sinks=[sink])
        ledger.checkpoint("step-1", {"output": "x"})
        checkpoints = sink.by_type(EventType.CHECKPOINT_CREATED)
        assert len(checkpoints) == 1
        assert checkpoints[0].step_id == "step-1"
        assert ledger.checkpoints == checkpoints

    def test_new_ledger_emits_run_created(self) -> None:
        sink = MemoryEventSink()
        ledger = new_ledger("r", sinks=[sink])
        assert ledger.sequence == 1
        assert sink.events[0].event_type is EventType.RUN_CREATED
