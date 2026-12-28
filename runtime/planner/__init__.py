"""Structured planning and dependency validation for multi-agent runs."""

from __future__ import annotations

import json
from dataclasses import dataclass
from typing import Any

from runtime.agent_core.domain import StepType


class PlanError(ValueError):
    """The planner returned an invalid or unsafe execution plan."""


@dataclass(frozen=True)
class PlanStep:
    id: str
    title: str
    type: StepType
    depends_on: tuple[str, ...] = ()

    def to_dict(self) -> dict[str, Any]:
        return {
            "id": self.id,
            "title": self.title,
            "type": self.type.value,
            "depends_on": list(self.depends_on),
        }


@dataclass(frozen=True)
class Plan:
    goal: str
    steps: tuple[PlanStep, ...]

    def to_dict(self) -> dict[str, Any]:
        return {"goal": self.goal, "steps": [s.to_dict() for s in self.steps]}

    @classmethod
    def from_dict(cls, value: dict[str, Any]) -> Plan:
        goal = value.get("goal")
        raw_steps = value.get("steps")
        if not isinstance(goal, str) or not goal.strip():
            raise PlanError("plan goal must be a non-empty string")
        if not isinstance(raw_steps, list) or not raw_steps:
            raise PlanError("plan must contain at least one step")
        if len(raw_steps) > 30:
            raise PlanError("plan cannot contain more than 30 steps")
        steps: list[PlanStep] = []
        for raw in raw_steps:
            if not isinstance(raw, dict):
                raise PlanError("each plan step must be an object")
            step_id, title, kind = (
                raw.get("id"),
                raw.get("title"),
                raw.get("type"),
            )
            deps = raw.get("depends_on", [])
            if not isinstance(step_id, str) or not step_id.strip():
                raise PlanError("step id must be a non-empty string")
            if not isinstance(title, str) or not title.strip():
                raise PlanError(
                    f"step {step_id} title must be a non-empty string"
                )
            if not isinstance(deps, list) or not all(
                isinstance(d, str) for d in deps
            ):
                raise PlanError(
                    f"step {step_id} depends_on must be a string list"
                )
            if not isinstance(kind, str):
                raise PlanError(f"step {step_id} has unsupported type")
            try:
                step_type = StepType(kind)
            except (ValueError, TypeError) as error:
                raise PlanError(
                    f"step {step_id} has unsupported type"
                ) from error
            steps.append(PlanStep(step_id, title, step_type, tuple(deps)))
        plan = cls(goal.strip(), tuple(steps))
        plan.execution_order()
        return plan

    def execution_order(self) -> tuple[PlanStep, ...]:
        by_id = {step.id: step for step in self.steps}
        if len(by_id) != len(self.steps):
            raise PlanError("step ids must be unique")
        for step in self.steps:
            if len(set(step.depends_on)) != len(step.depends_on):
                raise PlanError(f"step {step.id} has duplicate dependencies")
            missing = set(step.depends_on) - by_id.keys()
            if missing:
                raise PlanError(
                    f"step {step.id} depends on unknown steps: "
                    f"{sorted(missing)}"
                )
            if step.id in step.depends_on:
                raise PlanError(f"step {step.id} cannot depend on itself")
        remaining = {step.id: step for step in self.steps}
        completed: set[str] = set()
        ordered: list[PlanStep] = []
        while remaining:
            ready = [
                s
                for s in self.steps
                if s.id in remaining and set(s.depends_on) <= completed
            ]
            if not ready:
                raise PlanError("plan dependencies contain a cycle")
            for step in ready:
                ordered.append(step)
                completed.add(step.id)
                del remaining[step.id]
        return tuple(ordered)


def parse_plan(text: str) -> Plan:
    """Parse a JSON plan, accepting an optional JSON markdown fence."""
    cleaned = text.strip()
    if cleaned.startswith("```"):
        lines = cleaned.splitlines()
        if len(lines) < 3 or not lines[-1].startswith("```"):
            raise PlanError("unterminated JSON code fence")
        cleaned = "\n".join(lines[1:-1])
    try:
        value = json.loads(cleaned)
    except json.JSONDecodeError as error:
        raise PlanError("planner response must be valid JSON") from error
    if not isinstance(value, dict):
        raise PlanError("planner response must be a JSON object")
    return Plan.from_dict(value)


__all__ = ["Plan", "PlanError", "PlanStep", "parse_plan"]
