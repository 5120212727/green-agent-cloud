"""Small deterministic evaluation runner for offline Agent regressions."""

from __future__ import annotations

import argparse
import importlib
import json
import sys
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from pathlib import Path
from time import monotonic
from typing import Any

from agent.session import Outcome, Session


@dataclass(frozen=True)
class EvalCase:
    name: str
    task: str
    expected: str | Callable[[Outcome], bool]


@dataclass(frozen=True)
class EvalResult:
    name: str
    passed: bool
    outcome: Outcome


@dataclass(frozen=True)
class EvalReport:
    results: tuple[EvalResult, ...]
    elapsed_seconds: float

    @property
    def total(self) -> int:
        return len(self.results)

    @property
    def passed(self) -> int:
        return sum(result.passed for result in self.results)

    @property
    def success_rate(self) -> float:
        return self.passed / self.total if self.total else 0.0

    @property
    def tool_calls(self) -> int:
        return sum(result.outcome.tool_calls for result in self.results)

    def summary(self) -> dict[str, Any]:
        return {
            "passed": self.passed,
            "total": self.total,
            "success_rate": self.success_rate,
            "tool_calls": self.tool_calls,
            "elapsed_seconds": self.elapsed_seconds,
        }


def run_evaluations(
    cases: Sequence[EvalCase],
    session_factory: Callable[[], Session],
) -> EvalReport:
    started = monotonic()
    results: list[EvalResult] = []
    for case in cases:
        outcome = session_factory().run(case.task)
        if callable(case.expected):
            passed = case.expected(outcome)
        else:
            passed = outcome.ok and case.expected in (outcome.text or "")
        results.append(EvalResult(case.name, passed, outcome))
    return EvalReport(tuple(results), monotonic() - started)


def load_cases(path: Path) -> list[EvalCase]:
    """Load JSONL cases with a literal expected substring."""
    cases: list[EvalCase] = []
    for line_number, line in enumerate(
        path.read_text(encoding="utf-8").splitlines(), 1
    ):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        try:
            record = json.loads(line)
        except json.JSONDecodeError as error:
            raise ValueError(
                f"Invalid evaluation JSON on line {line_number}"
            ) from error
        if not isinstance(record, dict):
            raise ValueError(f"Evaluation line {line_number} must be an object")
        name = record.get("name")
        task = record.get("task")
        expected = record.get("expected")
        if not (
            isinstance(name, str)
            and name
            and isinstance(task, str)
            and task
            and isinstance(expected, str)
            and expected
        ):
            raise ValueError(
                f"Evaluation line {line_number} needs non-empty "
                "name, task, expected"
            )
        cases.append(EvalCase(name=name, task=task, expected=expected))
    return cases


def report_json(report: EvalReport) -> str:
    """Serialize aggregate and per-case metrics for CI or later analysis."""
    data = report.summary()
    data["results"] = [
        {
            "name": result.name,
            "passed": result.passed,
            "error": result.outcome.error,
            "steps": result.outcome.steps,
            "tool_calls": result.outcome.tool_calls,
            "seconds": result.outcome.seconds,
        }
        for result in report.results
    ]
    return json.dumps(data, ensure_ascii=False, indent=2)


def demo_session_factory() -> Session:
    """Return a deterministic demo session without an API or network."""
    from agent.permissions import Decision, Permissions
    from agent.tools import Environment, load_tools
    from agent.workspace import Workspace

    class DemoProvider:
        model = "offline-demo"

        def respond(
            self, messages: Sequence[dict[str, Any]], tools: Any = None
        ) -> Any:
            task = next(
                (
                    str(message.get("content", ""))
                    for message in reversed(messages)
                    if message.get("role") == "user"
                ),
                "",
            )
            answer = "READY" if "READY" in task else "OK"
            return {
                "choices": [
                    {"message": {"role": "assistant", "content": answer}}
                ]
            }

    workspace = Workspace(Path.cwd())
    registry = load_tools(Environment(workspace))
    permissions = Permissions(workspace, lambda _description: Decision.DENY)
    return Session(
        provider=DemoProvider(), registry=registry, permissions=permissions
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run Green Agent evaluations")
    parser.add_argument("cases", type=Path, help="JSONL evaluation task file")
    parser.add_argument(
        "--factory",
        help="optional module:function returning a Session for each case",
    )
    parser.add_argument(
        "--demo",
        action="store_true",
        help="use the built-in deterministic Fake Provider (no API key)",
    )
    parser.add_argument(
        "--json", action="store_true", help="print machine-readable JSON"
    )
    args = parser.parse_args(argv)
    if args.demo and args.factory:
        parser.error("--demo and --factory cannot be combined")
    if not args.demo and not args.factory:
        parser.error("choose --demo or provide --factory module:function")
    cases = load_cases(args.cases)
    if args.demo:
        factory = demo_session_factory
    else:
        module_name, separator, function_name = args.factory.partition(":")
        if not separator or not module_name or not function_name:
            parser.error("--factory must use module:function syntax")
        candidate = getattr(
            importlib.import_module(module_name), function_name, None
        )
        if not callable(candidate):
            parser.error(f"Session factory not found: {args.factory}")
        factory = candidate
    report = run_evaluations(cases, factory)
    print(report_json(report) if args.json else report.summary())
    return 0 if report.passed == report.total else 1


if __name__ == "__main__":
    sys.exit(main())
