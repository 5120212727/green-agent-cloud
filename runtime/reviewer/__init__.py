"""Reviewer decision contract for multi-agent runs."""

from __future__ import annotations

import json
from dataclasses import dataclass
from enum import StrEnum
from typing import Any


class ReviewStatus(StrEnum):
    APPROVED = "approved"
    NEEDS_REVISION = "needs_revision"
    FAILED = "failed"


@dataclass(frozen=True)
class Review:
    status: ReviewStatus
    summary: str
    findings: tuple[str | dict[str, str], ...] = ()

    def to_dict(self) -> dict[str, Any]:
        return {
            "status": self.status.value,
            "summary": self.summary,
            "findings": list(self.findings),
        }


def parse_review(text: str) -> Review:
    """Parse and validate the reviewer's JSON response."""
    try:
        data = json.loads(text.strip())
        status = ReviewStatus(data["status"])
        summary = data["summary"]
        findings = data.get("findings", [])
    except (json.JSONDecodeError, KeyError, TypeError, ValueError) as error:
        raise ValueError(
            "review must contain status and summary JSON fields"
        ) from error
    if not isinstance(summary, str) or not summary.strip():
        raise ValueError("review summary must be a non-empty string")
    if not isinstance(findings, list):
        raise ValueError("expected findings array")
    fields = {"step_id", "reason", "suggestion"}
    for item in findings:
        if isinstance(item, str) and item.strip():
            continue
        if (
            not isinstance(item, dict)
            or set(item) != fields
            or not all(isinstance(v, str) and v.strip() for v in item.values())
        ):
            raise ValueError("invalid review finding")
    return Review(status, summary.strip(), tuple(findings))


__all__ = ["Review", "ReviewStatus", "parse_review"]
