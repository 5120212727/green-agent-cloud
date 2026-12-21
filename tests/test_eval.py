from __future__ import annotations

import json
from pathlib import Path

import pytest

from agent.eval import (
    demo_session_factory,
    load_cases,
    main,
    report_json,
    run_evaluations,
)


def test_load_cases_validates_jsonl(tmp_path: Path) -> None:
    path = tmp_path / "tasks.jsonl"
    path.write_text(
        '{"name":"one","task":"Do one","expected":"ONE"}\n',
        encoding="utf-8",
    )
    assert load_cases(path)[0].name == "one"

    path.write_text("{bad json}\n", encoding="utf-8")
    with pytest.raises(ValueError, match="Invalid evaluation JSON on line 1"):
        load_cases(path)


def test_builtin_demo_runs_without_api() -> None:
    cases = load_cases(Path("evals/tasks.jsonl"))
    report = run_evaluations(cases, demo_session_factory)
    assert report.passed == report.total == 2
    assert report.tool_calls == 0
    payload = json.loads(report_json(report))
    assert payload["success_rate"] == 1.0
    assert len(payload["results"]) == 2


def test_cli_demo_returns_failure_exit_code(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
) -> None:
    path = tmp_path / "tasks.jsonl"
    path.write_text(
        '{"name":"unexpected","task":"Return READY","expected":"NO"}\n',
        encoding="utf-8",
    )
    monkeypatch.chdir(Path.cwd())
    assert main([str(path), "--demo", "--json"]) == 1
    output = json.loads(capsys.readouterr().out)
    assert output["passed"] == 0
    assert output["total"] == 1
