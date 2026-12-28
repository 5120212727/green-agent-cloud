"""Dependency-aware execution and bounded review/revision orchestration."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from runtime.planner import Plan, PlanStep
from runtime.reviewer import Review, ReviewStatus


@dataclass(frozen=True)
class StepResult:
    step: PlanStep
    output: Any
    attempts: int


@dataclass(frozen=True)
class WorkflowResult:
    plan: Plan
    steps: tuple[StepResult, ...]
    review: Review
    review_rounds: int


def execute_workflow(
    plan: Plan,
    execute_step: Callable[[PlanStep, dict[str, Any], int], Any],
    review: Callable[[Plan, tuple[StepResult, ...], int], Review],
    *,
    max_review_rounds: int = 2,
) -> WorkflowResult:
    """Run steps after dependencies finish, then allow bounded revision rounds.

    A revision reruns steps identified by the review findings using step IDs.
    An empty finding list reruns every step, which makes an ambiguous review
    conservative and guarantees a bounded, auditable outcome.
    """
    if max_review_rounds < 0:
        raise ValueError("max_review_rounds cannot be negative")
    order = plan.execution_order()
    results: dict[str, StepResult] = {}
    current_review = Review(ReviewStatus.FAILED, "not reviewed")
    for round_number in range(max_review_rounds + 1):
        targets = set(results)
        if round_number == 0:
            targets = {step.id for step in order}
        elif results:
            requested = set(current_review.findings)
            targets = requested & results.keys()
            if not targets:
                targets = {step.id for step in order}
            else:
                changed = True
                while changed:
                    changed = False
                    for step in order:
                        if (
                            step.id not in targets
                            and set(step.depends_on) & targets
                        ):
                            targets.add(step.id)
                            changed = True
        for step in order:
            if step.id not in targets:
                continue
            inputs = {dep: results[dep].output for dep in step.depends_on}
            output = execute_step(step, inputs, round_number + 1)
            results[step.id] = StepResult(step, output, round_number + 1)
        snapshot = tuple(results[step.id] for step in order)
        current_review = review(plan, snapshot, round_number + 1)
        if current_review.status != ReviewStatus.NEEDS_REVISION:
            return WorkflowResult(
                plan, snapshot, current_review, round_number + 1
            )
        if round_number == max_review_rounds:
            return WorkflowResult(
                plan, snapshot, current_review, round_number + 1
            )
    raise AssertionError("unreachable workflow state")


__all__ = ["StepResult", "WorkflowResult", "execute_workflow"]
