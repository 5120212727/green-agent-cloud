"""Dependency-aware execution and bounded review/revision orchestration."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from runtime.planner import Plan, PlanStep
from runtime.reviewer import Review, ReviewStatus


class StepBudgetExceeded(RuntimeError):
    """The shared Run-level execution budget has been exhausted."""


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
    max_total_steps: int | None = None,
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
    total_steps = 0
    current_review: Review = Review(ReviewStatus.FAILED, "not reviewed")
    targets = {step.id for step in order}
    for round_number in range(max_review_rounds + 1):
        for step in order:
            # Topological order propagates invalidation in one pass.
            if step.id not in targets and targets.isdisjoint(step.depends_on):
                continue
            targets.add(step.id)
            inputs = {dep: results[dep].output for dep in step.depends_on}
            if round_number and targets:
                inputs["__review"] = current_review.to_dict()
            if max_total_steps is not None and total_steps >= max_total_steps:
                raise StepBudgetExceeded("shared execution budget exhausted")
            previous = results.get(step.id)
            attempt = previous.attempts + 1 if previous else 1
            output = execute_step(step, inputs, attempt)
            total_steps += 1
            results[step.id] = StepResult(step, output, attempt)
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
        targets = {
            f if isinstance(f, str) else f["step_id"]
            for f in current_review.findings
        }
        if not targets or not targets <= results.keys():
            targets = set(results)
    raise AssertionError("unreachable workflow state")


__all__ = ["StepResult", "WorkflowResult", "execute_workflow"]
