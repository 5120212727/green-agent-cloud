from __future__ import annotations

import pytest

from runtime.executor import execute_workflow
from runtime.planner import Plan, PlanError, parse_plan
from runtime.reviewer import Review, ReviewStatus, parse_review


def test_plan_parses_and_orders_steps_by_dependencies() -> None:
    plan = parse_plan(
        "```json\n"
        '{"goal":"ship fix","steps":['
        '{"id":"check","title":"run checks","type":"check",'
        '"depends_on":["edit"]},'
        '{"id":"edit","title":"make change","type":"edit"},'
        '{"id":"inspect","title":"inspect code","type":"analysis"}]}'
        "\n```"
    )
    assert [step.id for step in plan.execution_order()] == [
        "edit",
        "inspect",
        "check",
    ]
    assert Plan.from_dict(plan.to_dict()) == plan


@pytest.mark.parametrize(
    "steps",
    [
        [
            {
                "id": "a",
                "title": "A",
                "type": "analysis",
                "depends_on": ["missing"],
            }
        ],
        [
            {"id": "a", "title": "A", "type": "analysis", "depends_on": ["b"]},
            {"id": "b", "title": "B", "type": "edit", "depends_on": ["a"]},
        ],
        [
            {"id": "a", "title": "A", "type": "analysis"},
            {"id": "a", "title": "duplicate", "type": "analysis"},
        ],
    ],
)
def test_plan_rejects_invalid_dependency_graph(
    steps: list[dict[str, object]],
) -> None:
    with pytest.raises(PlanError):
        Plan.from_dict({"goal": "task", "steps": steps})


def test_workflow_runs_dependencies_then_revises_requested_step() -> None:
    plan = Plan.from_dict(
        {
            "goal": "complete work",
            "steps": [
                {"id": "inspect", "title": "inspect", "type": "analysis"},
                {
                    "id": "edit",
                    "title": "edit",
                    "type": "edit",
                    "depends_on": ["inspect"],
                },
                {
                    "id": "check",
                    "title": "check",
                    "type": "check",
                    "depends_on": ["edit"],
                },
            ],
        }
    )
    calls: list[tuple[str, int, dict[str, object]]] = []

    def execute(step: object, inputs: dict[str, object], attempt: int) -> str:
        calls.append((step.id, attempt, inputs))  # type: ignore[attr-defined]
        return f"{step.id}-{attempt}"  # type: ignore[attr-defined]

    reviews = iter(
        [
            Review(
                ReviewStatus.NEEDS_REVISION,
                "check needs another run",
                ("check",),
            ),
            Review(ReviewStatus.APPROVED, "looks good"),
        ]
    )
    result = execute_workflow(plan, execute, lambda *_: next(reviews))
    assert [item[0] for item in calls] == ["inspect", "edit", "check", "check"]
    assert calls[1][2] == {"inspect": "inspect-1"}
    assert calls[2][2] == {"edit": "edit-1"}
    assert result.review.status == ReviewStatus.APPROVED
    assert result.review_rounds == 2


def test_revision_reruns_all_steps_depending_on_the_changed_step() -> None:
    plan = Plan.from_dict(
        {
            "goal": "edit and verify",
            "steps": [
                {"id": "edit", "title": "edit", "type": "edit"},
                {
                    "id": "check",
                    "title": "check",
                    "type": "check",
                    "depends_on": ["edit"],
                },
            ],
        }
    )
    executed: list[str] = []
    reviews = iter(
        [
            Review(ReviewStatus.NEEDS_REVISION, "redo edit", ("edit",)),
            Review(ReviewStatus.APPROVED, "verified"),
        ]
    )
    result = execute_workflow(
        plan,
        lambda step, _inputs, _attempt: executed.append(step.id) or step.id,
        lambda *_: next(reviews),
    )
    assert executed == ["edit", "check", "edit", "check"]
    assert result.review.status == ReviewStatus.APPROVED


def test_workflow_stops_after_bounded_revision_rounds() -> None:
    plan = Plan.from_dict(
        {
            "goal": "work",
            "steps": [{"id": "one", "title": "one", "type": "analysis"}],
        }
    )
    reviews = 0

    def reject(*_: object) -> Review:
        nonlocal reviews
        reviews += 1
        return Review(ReviewStatus.NEEDS_REVISION, "still needs work", ("one",))

    result = execute_workflow(
        plan, lambda *_: "done", reject, max_review_rounds=1
    )
    assert reviews == 2
    assert result.review.status == ReviewStatus.NEEDS_REVISION
    assert result.review_rounds == 2


def test_review_parser_checks_contract() -> None:
    parsed = parse_review(
        '{"status":"approved","summary":"verified","findings":[]}'
    )
    assert parsed.status == ReviewStatus.APPROVED
    assert parsed.to_dict()["summary"] == "verified"
    with pytest.raises(ValueError):
        parse_review('{"status":"maybe","summary":"unknown"}')
