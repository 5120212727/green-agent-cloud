"""Live phase five acceptance against an isolated database and broker."""

import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import uuid
from concurrent import futures
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import grpc

from runtime.server.gen.agentruntime.v1 import agent_runtime_pb2_grpc as rpc
from runtime.server.service import AgentRuntimeService
from tests.test_agent import tool_call
from tests.test_phase4_runner import JsonQueueProvider


def serve(multi):
    server = grpc.server(futures.ThreadPoolExecutor(max_workers=8))
    service = AgentRuntimeService(multi_agent=multi)

    def provider(model):
        def write(n):
            call = tool_call(
                f"c{n}",
                "write",
                {"path": f"private-{n}.txt", "content": f"marker-{n}"},
            )
            return {
                "choices": [
                    {
                        "message": {
                            "role": "assistant",
                            "content": None,
                            "tool_calls": [call],
                        }
                    }
                ]
            }

        seq = [write(1), "done"]
        if multi:
            plan = {
                "goal": "edit",
                "steps": [
                    {"id": "first", "title": "first", "type": "edit"},
                    {
                        "id": "second",
                        "title": "second",
                        "type": "edit",
                        "depends_on": ["first"],
                    },
                ],
            }
            seq = [
                json.dumps(plan),
                *seq,
                write(2),
                "finished",
                '{"status":"approved","summary":"verified","findings":[]}',
            ]
        return JsonQueueProvider(*seq)

    service._get_provider = provider
    rpc.add_AgentRuntimeServicer_to_server(service, server)
    assert server.add_insecure_port(os.environ["RUNTIME_ADDR"])
    server.start()
    server.wait_for_termination()


def address():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return "127.0.0.1:" + str(sock.getsockname()[1])


def api(path, body=None, token="", expected=200, stream=False, last=None):
    req = Request(
        "http://" + os.environ["HTTP_ADDR"] + "/api/v1/" + path,
        headers={
            "Authorization": "Bearer " + token,
            "Content-Type": "application/json",
        },
        data=None if body is None else json.dumps(body).encode(),
    )
    if last is not None:
        req.add_header("Last-Event-ID", str(last))
    try:
        res = urlopen(req, timeout=15)
    except HTTPError as err:
        res = err
    assert res.status == expected, (path, res.status, res.read())
    if stream:
        return res
    with res:
        return json.load(res)


def login():
    data = {
        "email": uuid.uuid4().hex + "@example.org",
        "password": uuid.uuid4().hex,
    }
    api("auth/register", dict(data, username="tester"), expected=201)
    return api("auth/login", data)["token"]


def frames(response):
    with response:
        fields = {}
        for line in response:
            if line.strip():
                key, value = line.decode().strip().split(": ", 1)
                fields[key] = value
            elif fields:
                data = json.loads(fields["data"])
                if fields["event"] == "stream.end":
                    yield data["status"]
                    return
                assert (
                    int(fields["id"]) == data["sequence"]
                    and fields["event"] == data["event_type"]
                )
                yield data
                fields = {}


def scenario(project, owner, other, actions, process):
    key = uuid.uuid4().hex
    path = f"projects/{project}/tasks"
    body = {"prompt": "edit", "idempotency_key": key}
    job = api(path, body, owner, 201)
    rid = job["run_id"]
    tid = job["task_id"]
    assert api(path, body, owner)["run_id"] == rid
    run = "runs/" + rid
    events = run + "/events"
    stream = events + "/stream"
    api(events, None, other, 404)
    api(stream, None, other, 404)
    seen = []
    written = []
    for n, action in enumerate(actions, 1):
        with api(
            stream + "?after=0", token=owner, stream=True, last=len(seen)
        ) as res:
            for e in frames(res):
                assert isinstance(e, dict), e
                seen.append(e)
                if e["event_type"] == "approval.required":
                    break
            else:
                raise AssertionError("missing approval")
        aid = e["payload"]["approval_id"]
        assert aid == e["id"]
        approve = f"approvals/{aid}/approve"
        reject = f"approvals/{aid}/reject"
        api(approve, {}, other, 404)
        (folder,) = Path(os.environ["WORKSPACE_ROOT"]).glob(
            f"*/{project}/{rid}"
        )
        file = folder / f"private-{n}.txt"
        assert not file.exists()
        if action == "crash":
            process.kill()
            process.wait(timeout=5)
        elif action == "cancel":
            assert api(run + "/cancel", {}, owner)["accepted"]
        else:
            url = approve if action == "approve" else reject
            decision = api(url, {}, owner)
            assert "arguments" not in decision
            assert api(url, {}, owner)["status"] == decision["status"]
            api(reject if url == approve else approve, {}, owner, 409)
            if url == approve:
                written.append(n)
    tail = list(
        frames(
            api(stream + "?after=" + str(len(seen)), token=owner, stream=True)
        )
    )
    status = tail.pop()
    seen.extend(tail)
    if action == "cancel" and written:
        assert status == "failed" and seen[-1]["event_type"] == "control.failed"
        assert seen[-1]["payload"]["error_code"] == "EXECUTION_UNCERTAIN"
        assert not seen[-1]["payload"]["retryable"]
        assert len(api("tasks/" + tid + "/runs", token=owner)["runs"]) == 1
    else:
        expected = {"cancel": "cancelled", "crash": "failed"}
        assert status == expected.get(action, "completed"), status
    if action in ("cancel", "crash"):
        api(approve, {}, owner, 409)
    detail = api(run, token=owner)
    assert detail["status"] == status and not detail.get("lease_until")
    if action != "crash":
        assert api("tasks/" + tid, token=owner)["status"] == status
    pages = []
    while True:
        page = api(events + f"?limit=3&after={len(pages)}", token=owner)
        pages.extend(page["events"])
        if not page["has_more"]:
            break
        assert page["next_after"] == len(pages)
    assert pages == seen and [x["sequence"] for x in seen] == list(
        range(1, len(seen) + 1)
    )
    assert all(x["run_id"] == rid for x in seen)
    assert "private-" not in json.dumps(pages) and "marker-" not in json.dumps(
        pages
    )
    assert sum(x["event_type"] == "tool.called" for x in seen) == len(written)
    for i in range(1, len(actions) + 1):
        target = folder / f"private-{i}.txt"
        if i in written:
            assert target.read_text() == f"marker-{i}"
        else:
            assert not target.exists()
    print(actions, rid, status, len(seen), written, flush=True)
    return tid


def main():
    if (
        not all(os.environ.get(k) for k in ("DATABASE_URL", "RABBITMQ_URL"))
        or os.environ.get("PHASE5_ISOLATED") != "1"
        or not __debug__
    ):
        raise SystemExit(
            "Require isolated DB and broker, PHASE5_ISOLATED=1 and assertions"
        )
    with tempfile.TemporaryDirectory() as tmp:
        os.environ.update(
            HTTP_ADDR=address(),
            RUNTIME_ADDR=address(),
            WORKSPACE_ROOT=tmp,
            GIN_MODE="test",
        )
        children = []

        def start(args, addr=None):
            proc = subprocess.Popen(args, stdout=subprocess.DEVNULL)
            children.append(proc)
            if addr:
                for _ in range(100):
                    assert proc.poll() is None, args
                    try:
                        with socket.create_connection(
                            ("127.0.0.1", int(addr.split(":")[1])), timeout=0.2
                        ):
                            return proc
                    except OSError:
                        time.sleep(0.1)
                raise TimeoutError(addr)
            return proc

        def runtime(mode):
            return start(
                [sys.executable, "-m", "tests.phase5_live", mode],
                os.environ["RUNTIME_ADDR"],
            )

        try:
            for cmd in ["api", "worker"]:
                subprocess.run(
                    [
                        "go",
                        "-C",
                        "server",
                        "build",
                        "-o",
                        str(Path(tmp) / (cmd + ".exe")),
                        "./cmd/" + cmd,
                    ],
                    check=True,
                )
            proc = runtime("single")
            start([str(Path(tmp) / "api.exe")], os.environ["HTTP_ADDR"])
            worker = start([str(Path(tmp) / "worker.exe")])
            owner, other = login(), login()
            project = api("projects", {"name": "live"}, owner, 201)["id"]
            for action in ("approve", "reject", "cancel", "crash"):
                tid = scenario(project, owner, other, [action], proc)
            proc = runtime("multi")
            for _ in range(120):
                attempts = api("tasks/" + tid + "/runs", token=owner)["runs"]
                if len(attempts) > 1:
                    retry = "runs/" + attempts[-1]["id"]
                    retry_events = api(retry + "/events", token=owner)["events"]
                    if (
                        retry_events
                        and retry_events[-1]["event_type"]
                        == "approval.required"
                    ):
                        break
                time.sleep(0.1)
            else:
                raise TimeoutError("retry not waiting")
            assert api(retry + "/cancel", {}, owner)["accepted"]
            assert (
                list(
                    frames(
                        api(retry + "/events/stream", token=owner, stream=True)
                    )
                )[-1]
                == "cancelled"
            )
            print("recovered", retry, flush=True)
            for actions in [
                ["approve", "reject"],
                ["reject", "approve"],
                ["approve", "approve"],
                ["approve", "cancel"],
            ]:
                scenario(project, owner, other, actions, proc)
            assert worker.poll() is None
        finally:
            for proc in reversed(children):
                if proc.poll() is None:
                    proc.terminate()
                proc.wait(timeout=5)


if __name__ == "__main__":
    if len(sys.argv) == 1:
        main()
    else:
        serve(sys.argv[1] == "multi")
