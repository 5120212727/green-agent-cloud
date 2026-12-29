"""The Runtime gRPC server: event bridging and the AgentRuntime service.

Covers the Python side of the gRPC contract end to end, using an in-process
gRPC server (a real ``grpc.server`` on a random port) so the servicer, the
generated stub, and the event bridge are exercised together without the Go
control plane.

The runner bridge is tested directly with a fake provider, mirroring how
``test_runtime_events`` drives the loop without a network.
"""

from __future__ import annotations

import json
from typing import Any

import grpc
import pytest

from runtime.agent_core.domain import AgentEvent, EventType
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2 as pb
from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2_grpc as pbgrpc
from runtime.server.runner import _event_to_proto, execute
from tests.test_agent import (
    FakeMessage,
    FakeProvider,
    make_tool,
    reply,
    tool_call,
)

ECHO = make_tool("echo", lambda args: f"echo:{args.get('text', '')}")


class TestEventToProto:
    def test_fields_map_one_to_one(self) -> None:
        event = AgentEvent(
            run_id="run-1",
            sequence=7,
            event_type=EventType.TOOL_CALLED,
            step_id="step-1",
            payload={"name": "echo", "args": {"text": "hi"}},
        )
        proto = _event_to_proto(event)
        assert proto.event_id == event.id
        assert proto.run_id == "run-1"
        assert proto.sequence == 7
        assert proto.event_type == "tool.called"
        assert proto.step_id == "step-1"
        assert json.loads(proto.payload) == {
            "name": "echo",
            "args": {"text": "hi"},
        }
        assert proto.created_at == event.created_at

    def test_empty_step_id_is_empty_string(self) -> None:
        event = AgentEvent(
            run_id="r", sequence=1, event_type=EventType.RUN_CREATED
        )
        assert _event_to_proto(event).step_id == ""


class TestExecuteBridge:
    def test_happy_path_yields_terminal_run_completed(self) -> None:
        call = tool_call("c1", "echo", {"text": "hi"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        events = list(
            execute(
                run_id="run-1",
                task_id="task-1",
                workspace=".",
                prompt="do it",
                model="fake",
                max_steps=30,
                provider=provider,
                registry={"echo": ECHO},
            )
        )
        kinds = [e.event_type for e in events]
        assert kinds[0] == "run.created"
        assert kinds[-1] == "run.completed"
        assert "tool.called" in kinds
        assert "tool.completed" in kinds
        first_step = events[kinds.index("step.started")].step_id
        assert first_step
        assert {
            e.step_id for e in events if e.event_type.startswith("tool.")
        } == {first_step}
        # sequence is contiguous across the bridge
        assert [e.sequence for e in events] == list(range(1, len(events) + 1))

    def test_every_event_carries_the_request_run_id(self) -> None:
        provider = FakeProvider([reply(FakeMessage("done"))])
        events = list(
            execute(
                run_id="run-abc",
                task_id="",
                workspace=".",
                prompt="hi",
                model="fake",
                max_steps=30,
                provider=provider,
                registry={},
            )
        )
        assert events
        assert all(e.run_id == "run-abc" for e in events)

    def test_runner_streams_events_while_provider_is_waiting(self) -> None:
        import threading

        entered = threading.Event()
        release = threading.Event()

        class BlockingProvider:
            model = "fake"

            def respond(self, messages: Any, tools: Any = None) -> Any:
                entered.set()
                assert release.wait(timeout=2)
                return reply(FakeMessage("done"))

        events = execute(
            run_id="live-run",
            task_id="",
            workspace=".",
            prompt="hi",
            model="fake",
            max_steps=30,
            provider=BlockingProvider(),
            registry={},
        )
        assert next(events).event_type == "run.created"
        assert next(events).event_type == "run.started"
        assert next(events).event_type == "step.started"
        assert entered.wait(timeout=1)
        release.set()
        remaining = list(events)
        assert remaining[-1].event_type == "run.completed"

    def test_stop_callback_cancels_the_run(self) -> None:
        call = tool_call("c1", "echo", {})
        provider = FakeProvider([reply(FakeMessage(None, [call]))] * 5)
        polls = iter([False, True])
        events = list(
            execute(
                run_id="run-1",
                task_id="",
                workspace=".",
                prompt="hi",
                model="fake",
                max_steps=30,
                provider=provider,
                registry={"echo": ECHO},
                stop=lambda: next(polls),
            )
        )
        assert events[-1].event_type == "run.cancelled"

    def test_cancel_unblocks_full_queue(self, monkeypatch):
        import threading

        from runtime.server import runner

        monkeypatch.setattr(runner, "EVENT_BUFFER_SIZE", 1)
        cancel = threading.Event()
        provider = FakeProvider([])
        stream = execute(
            run_id="backpressure",
            task_id="t",
            workspace=".",
            prompt="go",
            model="test",
            max_steps=1,
            provider=provider,
            registry={},
            stop=cancel.is_set,
        )
        assert next(stream).event_type == "run.created"
        worker = next(
            t
            for t in threading.enumerate()
            if t.name == "agent-run-backpressure"
        )
        cancel.set()
        worker.join(timeout=2)
        assert not worker.is_alive()
        events = list(stream)
        assert events[-1].event_type == "run.cancelled"
        assert [e.sequence for e in events] == list(range(2, len(events) + 2))
        assert not provider.calls

    def test_cancel_flushes_blocked_tool_result(self, monkeypatch):
        import threading

        from runtime.server import runner

        monkeypatch.setattr(runner, "EVENT_BUFFER_SIZE", 1)
        cancel = threading.Event()
        executed = threading.Event()
        calls = []

        def effect(args):
            calls.append(args)
            executed.set()
            return "saved"

        batch = [tool_call(k, "save", {}) for k in ("first", "second")]
        stream = execute(
            run_id="flush",
            task_id="",
            workspace=".",
            prompt="go",
            model="fake",
            max_steps=1,
            stop=cancel.is_set,
            provider=FakeProvider([reply(FakeMessage(None, batch))]),
            registry={"save": make_tool("save", effect)},
        )
        events = [next(stream) for _ in range(3)]
        assert events[-1].event_type == "step.started"
        assert executed.wait(2)  # tool.called now occupies the only slot.
        worker = next(
            t for t in threading.enumerate() if t.name == "agent-run-flush"
        )
        cancel.set()
        worker.join(2)
        assert not worker.is_alive()
        events.extend(stream)
        assert calls == [{}]
        assert [e.sequence for e in events] == list(range(1, 7))
        assert [e.event_type for e in events[3:]] == [
            "tool.called",
            "tool.completed",
            "run.cancelled",
        ]
        assert events[3].step_id == events[4].step_id
        result = json.loads(events[4].payload)
        assert result["call_id"] == "first"
        assert result["preview"] == "saved"

    def test_cancel_during_step_emit(self, monkeypatch):
        import threading

        from runtime.server import runner

        entered, cancel = threading.Event(), threading.Event()
        emit = runner._SinkAdapter.emit

        def blocked(sink, event):
            if event.event_type == EventType.STEP_STARTED:
                entered.set()
                assert cancel.wait(2)
            emit(sink, event)

        monkeypatch.setattr(runner._SinkAdapter, "emit", blocked)
        provider = FakeProvider([])
        stream = execute(
            run_id="step",
            task_id="",
            workspace=".",
            prompt="go",
            model="fake",
            max_steps=1,
            stop=cancel.is_set,
            provider=provider,
            registry={},
        )
        next(stream)
        assert entered.wait(2)
        cancel.set()
        assert [e.event_type for e in stream] == [
            "run.started",
            "step.started",
            "run.cancelled",
        ]
        assert not provider.calls

    def test_crash_synthesizes_run_failed(self) -> None:
        class Boom:
            model = "boom"

            def respond(self, messages: Any, tools: Any = None) -> Any:
                raise RuntimeError("provider-private-sentinel")

        events = list(
            execute(
                run_id="run-1",
                task_id="",
                workspace=".",
                prompt="hi",
                model="boom",
                max_steps=30,
                provider=Boom(),
                registry={},
            )
        )
        assert events[-1].event_type == "run.failed"
        assert all(
            b"provider-private-sentinel" not in event.payload
            for event in events
        )
        assert (
            json.loads(events[-1].payload)["error_code"]
            == "MODEL_REQUEST_FAILED"
        )


def test_stream_capacity_config(monkeypatch):
    from runtime.server.config import load

    monkeypatch.setenv("RUNTIME_MAX_WORKERS", "4")
    monkeypatch.setenv("RUNTIME_MAX_RUNS", "2")
    monkeypatch.delenv("RUNTIME_MAX_STREAMS", raising=False)
    assert load().max_streams == 3
    monkeypatch.setenv("RUNTIME_MAX_STREAMS", "1")
    assert load().max_streams == 1
    for invalid in ("0", "4", "5"):
        monkeypatch.setenv("RUNTIME_MAX_STREAMS", invalid)
        with pytest.raises(ValueError, match="RUNTIME_MAX_STREAMS"):
            load()


class TestAgentRuntimeService:
    """End-to-end: a real in-process gRPC server + generated stub."""

    @pytest.fixture()
    def service(self):
        from runtime.server.service import AgentRuntimeService

        return AgentRuntimeService(max_runs=2, max_streams=3)

    @pytest.fixture()
    def channel(self, service):
        from concurrent import futures

        server = grpc.server(futures.ThreadPoolExecutor(max_workers=4))
        pbgrpc.add_AgentRuntimeServicer_to_server(service, server)
        port = server.add_insecure_port("localhost:0")
        server.start()
        try:
            with grpc.insecure_channel(
                f"localhost:{port}", options=[("grpc.http2.bdp_probe", 0)]
            ) as channel:
                yield channel
        finally:
            server.stop(grace=0.1)

    @pytest.mark.parametrize(
        "mode", ["approved", "rejected", "wrong", "cancel", "disconnected"]
    )
    def test_human_approval(self, channel, service, monkeypatch, mode):
        import queue

        from runtime.server import runner

        calls = []
        tool = make_tool(
            "write",
            lambda args: calls.append(args) or "Created private-path.txt",
            True,
        )
        monkeypatch.setattr(runner, "build_registry", lambda _: {"write": tool})
        call = tool_call("c1", "write", {"content": "private-marker"})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        monkeypatch.setattr(service, "_get_provider", lambda _: provider)
        responses = queue.Queue()
        responses.put(
            pb.RunRequest(
                run_id="human", prompt="edit", interactive_approval=True
            )
        )
        responses.put(pb.RunRequest(run_id="human"))
        stub = pbgrpc.AgentRuntimeStub(channel)
        stream = stub.ExecuteGuarded(
            iter(lambda: responses.get(timeout=5), None), timeout=5
        )
        try:
            required = next(
                e for e in stream if e.event_type == "approval.required"
            )
            assert not calls
            assert (
                json.loads(required.payload)["approval_id"] == required.event_id
            )
            assert b"private-marker" not in required.payload
            assert json.loads(required.approval_arguments) == {
                "content": "private-marker"
            }
            if mode == "cancel":
                assert stub.CancelRun(
                    pb.CancelRunRequest(run_id="human")
                ).accepted
                assert stream.code() == grpc.StatusCode.CANCELLED
            elif mode == "disconnected":
                responses.put(None)
                assert stream.code() == grpc.StatusCode.CANCELLED
            else:
                responses.put(
                    pb.RunRequest(
                        run_id="human",
                        approval_event_id="wrong"
                        if mode == "wrong"
                        else required.event_id,
                        approval_decision="approved"
                        if mode == "wrong"
                        else mode,
                    )
                )
                if mode == "wrong":
                    assert stream.code() == grpc.StatusCode.INVALID_ARGUMENT
                else:
                    if mode == "approved":
                        event = next(stream)
                        assert event.event_type == "tool.called" and not calls
                        assert b"private-marker" not in event.payload
                        responses.put(
                            pb.RunRequest(
                                run_id="human", tool_event_id=event.event_id
                            )
                        )
                    rest = list(stream)
                    assert rest[0].event_type == "tool.completed"
                    assert all(
                        b"private-path.txt" not in e.payload for e in rest
                    )
                    assert json.loads(rest[0].payload)["status"] == (
                        "ok" if mode == "approved" else "denied"
                    )
                    assert rest[-1].event_type == "run.completed"
                    assert not any(
                        e.event_type.startswith("approval.") for e in rest
                    )
            assert calls == (
                [{"content": "private-marker"}] if mode == "approved" else []
            )
        finally:
            responses.put(None)
            stream.cancel()

    @pytest.mark.parametrize("auto", [False, True])
    def test_guarded_requires_bridge_before_provider(
        self, channel, service, monkeypatch, auto
    ):
        providers = []
        monkeypatch.setattr(service, "_auto_approve", auto)
        monkeypatch.setattr(service, "_get_provider", providers.append)
        stub = pbgrpc.AgentRuntimeStub(channel)
        legacy = pb.RunRequest(run_id="legacy", workspace=".", prompt="edit")
        stream = stub.ExecuteGuarded(
            iter([legacy, pb.RunRequest(run_id="legacy")]), timeout=3
        )
        assert stream.code() == grpc.StatusCode.FAILED_PRECONDITION
        assert not providers

    def test_tool_ack_cannot_start_run(self, channel, service, monkeypatch):
        providers = []

        def provider(model):
            providers.append(model)
            return FakeProvider([reply(FakeMessage("done"))])

        monkeypatch.setattr(service, "_get_provider", provider)
        stub = pbgrpc.AgentRuntimeStub(channel)
        request = pb.RunRequest(
            interactive_approval=True, run_id="startup", prompt="hello"
        )
        invalid = pb.RunRequest(run_id="startup", tool_event_id="unrelated")
        for _ in range(4):  # More than the fixture's stream and run limits.
            stream = stub.ExecuteGuarded(iter([request, invalid]), timeout=3)
            with pytest.raises(grpc.RpcError) as error:
                list(stream)
            assert error.value.code() == grpc.StatusCode.INVALID_ARGUMENT
            assert not service._cancels
            assert not providers
        confirm = pb.RunRequest(run_id="startup")
        events = list(stub.ExecuteGuarded(iter([request, confirm]), timeout=3))
        assert events[-1].event_type == "run.completed"
        assert len(providers) == 1

    @pytest.mark.parametrize("mode", ["valid", "wrong", "replay"])
    def test_tool_requires_durable_ack(
        self, channel, service, monkeypatch, mode
    ):
        import queue

        from runtime.server import runner

        calls = []
        tool = make_tool("echo", lambda args: calls.append(args) or "ok")
        monkeypatch.setattr(runner, "build_registry", lambda _: {"echo": tool})
        call = tool_call("c1", "echo", {"text": "hi"})
        tools = [call]
        if mode == "replay":
            tools.append(tool_call("c2", "echo", {"text": "second"}))
        provider = FakeProvider(
            [reply(FakeMessage(None, tools)), reply(FakeMessage("done"))]
        )
        monkeypatch.setattr(service, "_get_provider", lambda _: provider)
        ack = queue.Queue()

        def requests():
            yield pb.RunRequest(
                interactive_approval=True, run_id="tool", prompt="hi"
            )
            yield pb.RunRequest(run_id="tool")
            for _ in tools:
                yield pb.RunRequest(
                    run_id="tool", tool_event_id=ack.get(timeout=3)
                )

        stream = pbgrpc.AgentRuntimeStub(channel).ExecuteGuarded(
            requests(), timeout=5
        )
        event = next(e for e in stream if e.event_type == "tool.called")
        assert not calls
        ack.put("wrong" if mode == "wrong" else event.event_id)
        if mode == "replay":
            second = next(e for e in stream if e.event_type == "tool.called")
            assert second.event_id != event.event_id
            ack.put(event.event_id)
            assert stream.code() == grpc.StatusCode.INVALID_ARGUMENT
            assert calls == [{"text": "hi"}]
        elif mode == "valid":
            assert list(stream)[-1].event_type == "run.completed"
            assert len(calls) == 1
        else:
            assert stream.code() == grpc.StatusCode.INVALID_ARGUMENT
            assert not calls

    def test_multi_agent_guarded_run_requires_tool_confirmation(
        self, channel, service, monkeypatch
    ):
        import queue

        from runtime.server import runner

        service._multi_agent = True
        calls = []
        tool = make_tool("echo", lambda args: calls.append(args) or "ok")
        monkeypatch.setattr(runner, "build_registry", lambda _: {"echo": tool})
        plan = json.dumps(
            {
                "goal": "use echo",
                "steps": [{"id": "edit", "title": "use echo", "type": "edit"}],
            }
        )
        provider = FakeProvider(
            [
                reply(FakeMessage(plan)),
                reply(
                    FakeMessage(None, [tool_call("c1", "echo", {"text": "hi"})])
                ),
                reply(FakeMessage("tool step finished")),
                reply(
                    FakeMessage(
                        json.dumps(
                            {
                                "status": "approved",
                                "summary": "tool result verified",
                                "findings": [],
                            }
                        )
                    )
                ),
            ]
        )
        monkeypatch.setattr(service, "_get_provider", lambda _: provider)
        acknowledgements = queue.Queue()

        def requests():
            yield pb.RunRequest(
                interactive_approval=True,
                run_id="multi-guarded",
                prompt="use echo",
                workspace=".",
            )
            yield pb.RunRequest(run_id="multi-guarded")
            yield pb.RunRequest(
                run_id="multi-guarded",
                tool_event_id=acknowledgements.get(timeout=3),
            )

        stream = pbgrpc.AgentRuntimeStub(channel).ExecuteGuarded(
            requests(), timeout=5
        )
        events = []
        for event in stream:
            events.append(event)
            if event.event_type == "tool.called":
                assert not calls
                acknowledgements.put(event.event_id)
        assert [event.event_type for event in events][-1] == "run.completed"
        assert any(event.event_type == "plan.created" for event in events)
        assert calls == [{"text": "hi"}]
        assert [event.sequence for event in events] == list(
            range(events[0].sequence, events[0].sequence + len(events))
        )

    @pytest.mark.parametrize("cancel", [True, False])
    def test_stalled_confirmation_releases_capacity(
        self, channel, service, monkeypatch, cancel
    ):
        import threading

        from runtime.server import service as module

        monkeypatch.setattr(module, "HANDSHAKE_TIMEOUT", 5 if cancel else 0.4)
        unblock = threading.Event()

        def requests(name):
            yield pb.RunRequest(interactive_approval=True, run_id=name)
            unblock.wait(6)

        stub = pbgrpc.AgentRuntimeStub(channel)
        streams = [
            stub.ExecuteGuarded(requests(name), timeout=4)
            for name in ("a", "b")
        ]
        try:
            for stream in streams:
                assert "registered" in dict(stream.initial_metadata())
            if cancel:
                for name in ("a", "b"):
                    assert stub.CancelRun(
                        pb.CancelRunRequest(run_id=name), timeout=1
                    ).accepted
            for stream in streams:
                assert stream.code() == (
                    grpc.StatusCode.CANCELLED
                    if cancel
                    else grpc.StatusCode.DEADLINE_EXCEEDED
                )
            assert not service._cancels
            monkeypatch.setattr(
                service,
                "_get_provider",
                lambda _: FakeProvider([reply(FakeMessage("ok"))]),
            )
            assert (
                list(stub.ExecuteRun(pb.RunRequest(run_id="next"), timeout=2))[
                    -1
                ].event_type
                == "run.completed"
            )
        finally:
            unblock.set()

    def test_guarded_registration(self, channel, service, monkeypatch):
        import threading

        called = []

        def provider(model):
            called.append(model)
            return FakeProvider([reply(FakeMessage("done"))])

        monkeypatch.setattr(service, "_get_provider", provider)
        stub = pbgrpc.AgentRuntimeStub(channel)
        allow = threading.Event()

        def requests():
            yield pb.RunRequest(
                interactive_approval=True, run_id="guarded", prompt="hi"
            )
            assert allow.wait(4)
            yield pb.RunRequest(run_id="guarded")

        stream = stub.ExecuteGuarded(requests(), timeout=5)
        assert dict(stream.initial_metadata())["registered"] == "guarded"
        assert not called
        assert stub.CancelRun(
            pb.CancelRunRequest(run_id="guarded"), timeout=1
        ).accepted
        allow.set()
        with pytest.raises(grpc.RpcError) as exc:
            list(stream)
        assert exc.value.code() == grpc.StatusCode.CANCELLED
        assert not called
        events = list(stub.ExecuteGuarded(requests(), timeout=5))
        assert events[-1].event_type == "run.completed"
        assert len(called) == 1

    def test_execute_run_streams_events(self, channel, monkeypatch) -> None:
        from runtime.server.service import AgentRuntimeService

        monkeypatch.setattr(
            AgentRuntimeService,
            "_get_provider",
            lambda self, model: FakeProvider([reply(FakeMessage("done"))]),
        )
        stub = pbgrpc.AgentRuntimeStub(channel)
        events = list(
            stub.ExecuteRun(
                pb.RunRequest(
                    run_id="run-1",
                    task_id="task-1",
                    workspace=".",
                    prompt="hi",
                    model="fake",
                    max_steps=30,
                )
            )
        )
        assert events
        assert events[0].event_type == "run.created"
        assert events[-1].event_type == "run.completed"
        assert [event.sequence for event in events] == list(
            range(1, len(events) + 1)
        )

    def test_concurrent_models(self, channel, monkeypatch):
        import threading
        from types import SimpleNamespace

        from agent.llm import Provider

        barrier = threading.Barrier(2)
        seen = []

        def create(*, model, **kwargs):
            seen.append(model)
            if model in ("one", "two"):
                barrier.wait(5)
            if model == "one":
                err = RuntimeError("busy")
                err.status_code = 503
                raise err
            return reply(FakeMessage("done"))

        client = SimpleNamespace(
            chat=SimpleNamespace(completions=SimpleNamespace(create=create))
        )
        template = Provider(
            model="default", fallbacks=["backup"], client=client
        )
        monkeypatch.setattr(
            "runtime.server.runner.build_provider", lambda: template
        )
        stub = pbgrpc.AgentRuntimeStub(channel)
        streams = {
            m: stub.ExecuteRun(
                pb.RunRequest(run_id=m, model=m, prompt="go"), timeout=10
            )
            for m in ("one", "two")
        }
        for model, stream in streams.items():
            events = list(stream)
            assert events[-1].event_type == "run.completed"
            step = next(e for e in events if e.event_type == "step.started")
            assert json.loads(step.payload)["model"] == model
        assert sorted(seen) == ["backup", "one", "two"]
        assert template.model == "default"

    @pytest.mark.parametrize("status", [503, 429])
    def test_cancel_prevents_fallback_and_retry(
        self, channel, monkeypatch, status
    ):
        import threading
        import time
        from types import SimpleNamespace

        from agent.llm import Provider, ProviderError

        entered, release = threading.Event(), threading.Event()
        seen = []

        def create(*, model, **kwargs):
            seen.append(model)
            if status == 503:
                entered.set()
                assert release.wait(5)
            raise ProviderError("busy", status_code=status)

        def backoff(delay):
            entered.set()
            time.sleep(delay)

        client = SimpleNamespace(
            chat=SimpleNamespace(completions=SimpleNamespace(create=create))
        )
        template = Provider(
            model="main", fallbacks=["backup"], client=client, sleep=backoff
        )
        monkeypatch.setattr(
            "runtime.server.runner.build_provider", lambda: template
        )
        stub = pbgrpc.AgentRuntimeStub(channel)
        stream = stub.ExecuteRun(pb.RunRequest(run_id="retry"), timeout=5)
        try:
            assert entered.wait(2)
            assert stub.CancelRun(
                pb.CancelRunRequest(run_id="retry"), timeout=1
            ).accepted
        finally:
            release.set()
        started = time.monotonic()
        assert [e.event_type for e in stream] == [
            "run.created",
            "run.started",
            "step.started",
            "run.cancelled",
        ]
        assert time.monotonic() - started < 1.5
        assert seen == ["main"]

    def test_cancel_under_load(self, channel, monkeypatch):
        import threading

        from runtime.server.service import AgentRuntimeService

        entered = threading.Barrier(3)
        release = threading.Event()

        class Blocked:
            model = "blocked"

            def respond(self, messages, tools):
                entered.wait(5)
                assert release.wait(8)
                return reply(FakeMessage(None, [tool_call("id", "echo", {})]))

        monkeypatch.setattr(
            AgentRuntimeService, "_get_provider", lambda self, model: Blocked()
        )
        stub = pbgrpc.AgentRuntimeStub(channel)
        streams = [
            stub.ExecuteRun(pb.RunRequest(run_id=k, prompt="test"), timeout=12)
            for k in ("a", "b")
        ]
        try:
            entered.wait(5)
            with pytest.raises(grpc.RpcError) as failure:
                list(stub.ExecuteRun(pb.RunRequest(run_id="extra"), timeout=2))
            assert failure.value.code() == grpc.StatusCode.RESOURCE_EXHAUSTED
            for k in ("a", "b"):
                assert stub.CancelRun(
                    pb.CancelRunRequest(run_id=k), timeout=2
                ).accepted
        finally:
            release.set()
        for stream in streams:
            kinds = [event.event_type for event in stream]
            assert kinds[-1] == "run.cancelled"
            assert "tool.called" not in kinds

    @staticmethod
    def assert_stream_capacity_restored(service):
        slots = service._stream_slots
        for _ in range(3):
            assert slots.acquire(timeout=2)
        for _ in range(3):
            slots.release()

    def test_slow_readers_leave_capacity_for_cancel(
        self, channel, service, monkeypatch
    ):
        import threading

        # Four RPC workers, three streams, two execution slots. Start the
        # slow readers sequentially so their Agents have already finished.
        done = {key: threading.Event() for key in ("a", "b")}
        unregister = service._unregister
        entered, release = threading.Event(), threading.Event()

        def finish(run_id):
            unregister(run_id)
            if run_id in done:
                done[run_id].set()

        class Blocked:
            model = "busy"

            def respond(self, messages, tools):
                entered.set()
                assert release.wait(10)
                return reply(FakeMessage("done"))

        def provider(model):
            if model == "busy":
                return Blocked()
            # Larger than the fixed HTTP/2 receive window, below the
            # per-message limit. Leave both clients unread.
            text = "x" * (3 * 1024 * 1024) if model == "slow" else "ok"
            return FakeProvider([reply(FakeMessage(text))])

        monkeypatch.setattr(service, "_get_provider", provider)
        monkeypatch.setattr(service, "_unregister", finish)
        stub = pbgrpc.AgentRuntimeStub(channel)
        slow = []
        try:
            for key, finished in done.items():
                slow.append(
                    stub.ExecuteRun(
                        pb.RunRequest(run_id=key, model="slow"), timeout=15
                    )
                )
                assert finished.wait(3)
            busy = stub.ExecuteRun(
                pb.RunRequest(run_id="busy", model="busy"), timeout=12
            )
            assert entered.wait(3)
            with pytest.raises(grpc.RpcError) as error:
                list(stub.ExecuteRun(pb.RunRequest(run_id="extra"), timeout=2))
            assert error.value.code() == grpc.StatusCode.RESOURCE_EXHAUSTED
            assert stub.CancelRun(
                pb.CancelRunRequest(run_id="busy"), timeout=2
            ).accepted
        finally:
            release.set()
            for stream in slow:
                stream.cancel()
        assert list(busy)[-1].event_type == "run.cancelled"
        self.assert_stream_capacity_restored(service)
        assert (
            list(stub.ExecuteRun(pb.RunRequest(run_id="next"), timeout=2))[
                -1
            ].event_type
            == "run.completed"
        )

    def test_disconnect_keeps_slot_until_tool_returns(
        self, channel, service, monkeypatch
    ):
        import threading

        entered, release = threading.Event(), threading.Event()
        detached, finished = threading.Event(), threading.Event()
        service._max_runs = 1
        unregister = service._unregister
        releases = []

        def finish(run_id):
            unregister(run_id)
            releases.append(run_id)
            finished.set()

        def stream(**kwargs):
            try:
                yield from execute(**kwargs)
            finally:
                detached.set()

        def block(args):
            entered.set()
            assert release.wait(8)
            return "done"

        call = tool_call("c1", "block", {})
        provider = FakeProvider(
            [reply(FakeMessage(None, [call])), reply(FakeMessage("done"))]
        )
        monkeypatch.setattr(service, "_get_provider", lambda model: provider)
        monkeypatch.setattr(service, "_unregister", finish)
        monkeypatch.setattr("runtime.server.service.execute", stream)
        monkeypatch.setattr(
            "runtime.server.runner.build_registry",
            lambda path: {"block": make_tool("block", block)},
        )
        stub = pbgrpc.AgentRuntimeStub(channel)
        first = stub.ExecuteRun(pb.RunRequest(run_id="old"), timeout=10)
        try:
            assert entered.wait(2)
            assert first.cancel()
            assert detached.wait(2)
            for run_id, code in [
                ("new", grpc.StatusCode.RESOURCE_EXHAUSTED),
                ("old", grpc.StatusCode.ALREADY_EXISTS),
            ]:
                with pytest.raises(grpc.RpcError) as failure:
                    list(
                        stub.ExecuteRun(pb.RunRequest(run_id=run_id), timeout=2)
                    )
                assert failure.value.code() == code
            assert not releases
        finally:
            release.set()
        assert finished.wait(2)
        events = list(stub.ExecuteRun(pb.RunRequest(run_id="new"), timeout=2))
        assert events[-1].event_type == "run.completed"
        assert releases == ["old", "new"]

    @pytest.mark.parametrize(
        "mode", ["init", "start", "failure", "cancel", "success"]
    )
    def test_slot_released_once(self, service, monkeypatch, mode):
        import threading
        from unittest.mock import Mock

        context = Mock()
        context.is_active.return_value = True
        unregister = Mock(wraps=service._unregister)
        monkeypatch.setattr(service, "_unregister", unregister)

        def provider(model):
            if mode == "init":
                raise RuntimeError("init")
            if mode == "cancel":
                assert service.CancelRun(
                    pb.CancelRunRequest(run_id="slot"), context
                ).accepted
            return FakeProvider(
                [] if mode == "failure" else [reply(FakeMessage("done"))]
            )

        monkeypatch.setattr(service, "_get_provider", provider)
        if mode == "start":
            monkeypatch.setattr(
                threading.Thread,
                "start",
                Mock(side_effect=RuntimeError("start")),
            )
        events = service.ExecuteRun(pb.RunRequest(run_id="slot"), context)
        if mode in ("init", "start"):
            with pytest.raises(RuntimeError, match=mode):
                list(events)
        else:
            expected = {
                "failure": "run.failed",
                "cancel": "run.cancelled",
                "success": "run.completed",
            }
            assert list(events)[-1].event_type == expected[mode]
        unregister.assert_called_once_with("slot")
        assert not service._cancels
        self.assert_stream_capacity_restored(service)

    def test_cancel_unknown_run_is_accepted_false(self, channel) -> None:
        stub = pbgrpc.AgentRuntimeStub(channel)
        resp = stub.CancelRun(pb.CancelRunRequest(run_id="nope"))
        assert resp.accepted is False
