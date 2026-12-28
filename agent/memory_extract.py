"""Deterministic extraction of low-risk long-term memory requests."""

from __future__ import annotations

import json
import re
from dataclasses import dataclass
from typing import Any

from agent.llm import ProviderError


@dataclass(frozen=True)
class MemoryCandidate:
    """A validated memory candidate extracted from one user task."""

    key: str
    value: str
    category: str
    confidence: float
    message: str


REMEMBER_NAME_RE = re.compile(
    r"(?:请)?(?:记住|牢记)[，,：:\s]*(?:以后)?(?:我)?(?:叫|是)\s*([\u4e00-\u9fffA-Za-z][\u4e00-\u9fffA-Za-z·_-]{0,39})"
)
REMEMBER_ASSISTANT_NAME_RE = re.compile(
    r"(?:请)?(?:(?:记住|牢记)[，,：:\s]*)?(?:以后)?(?:你|您)(?:就)?(?:叫|是)\s*([\u4e00-\u9fffA-Za-z][\u4e00-\u9fffA-Za-z·_-]{0,39})"
)
REMEMBER_USER_ALIAS_RE = re.compile(
    r"(?:请)?(?:(?:记住|牢记)[，,：:\s]*)?(?:以后)?(?:请)?(?:叫我|称呼我|称我为)\s*([\u4e00-\u9fffA-Za-z][\u4e00-\u9fffA-Za-z·_-]{0,39})"
)
REMEMBER_PREFERENCE_PATTERNS = (
    (
        re.compile(
            r"(?:以后|从现在起|今后).*?(?:回复|回答).*?(简短|详细|正式|口语化)"
        ),
        "response_style",
    ),
    (
        re.compile(
            r"(?:以后|从现在起|今后).*?(?:喜欢|偏好|优先使用)\s*(.{1,40})"
        ),
        "preference",
    ),
)
ASSISTANT_NAME_STATUS_RE = re.compile(r"^(?:那)?你(?:还)?记住(?:了吗|没有|没)$")


def extract_memory(task: str) -> MemoryCandidate | None:
    """Extract one low-risk long-term memory request, if present."""
    assistant_match = REMEMBER_ASSISTANT_NAME_RE.search(task)
    if assistant_match:
        name = assistant_match.group(1)
        return MemoryCandidate(
            "assistant_name",
            name,
            "addressing",
            0.98,
            f"已记住：以后我叫{name}。",
        )

    user_match = REMEMBER_NAME_RE.search(task) or REMEMBER_USER_ALIAS_RE.search(
        task
    )
    if user_match:
        name = user_match.group(1).removeprefix("为")
        return MemoryCandidate(
            "name", name, "addressing", 0.98, f"已记住：以后叫你{name}。"
        )

    for pattern, key in REMEMBER_PREFERENCE_PATTERNS:
        preference_match = pattern.search(task)
        if preference_match:
            value = preference_match.group(1).strip(" ，,。.!！")
            return MemoryCandidate(
                key,
                value,
                "preference",
                0.88,
                f"已记住你的长期偏好：{value}。",
            )
    return None


EXTRACTION_SYSTEM_PROMPT = "\n".join(
    (
        "Classify whether the user's message contains stable long-term memory.",
        "Return JSON only with should_remember, key, value, category, "
        "confidence.",
        "Remember stable identity, addressing, personal facts, and lasting "
        "preferences.",
        "Do not remember one-time tasks, temporary feelings, events, or "
        "questions.",
        "Use keys such as name, assistant_name, height, occupation, location, "
        "response_style, preference.",
        "Only set should_remember=true for clear persistence or stable facts.",
    )
)


def _candidate_from_json(raw: str) -> MemoryCandidate | None:
    """Validate a model-produced JSON candidate without trusting its prose."""
    text = raw.strip()
    if text.startswith("```"):
        text = text.strip("`").removeprefix("json").strip()
    try:
        data: Any = json.loads(text)
    except json.JSONDecodeError:
        return None
    if not isinstance(data, dict) or data.get("should_remember") is not True:
        return None
    key = data.get("key")
    value = data.get("value")
    category = data.get("category")
    confidence = data.get("confidence")
    if not (
        isinstance(key, str)
        and key.strip()
        and isinstance(value, str)
        and value.strip()
        and isinstance(category, str)
        and category.strip()
    ):
        return None
    if not isinstance(confidence, (int, float)) or not 0 <= confidence <= 1:
        return None
    return MemoryCandidate(
        key.strip(),
        value.strip(),
        category.strip(),
        float(confidence),
        f"已记住：{value.strip()}。",
    )


def likely_memory_candidate(task: str) -> bool:
    """Avoid an extra model request for clearly transient user messages."""
    markers = (
        "以后",
        "从现在起",
        "今后",
        "我的",
        "我身高",
        "我是一名",
        "我是一位",
        "我住在",
        "我喜欢",
        "我偏好",
        "我讨厌",
    )
    return any(marker in task for marker in markers)


def extract_memory_with_model(
    task: str, provider: Any
) -> MemoryCandidate | None:
    """Ask the configured model for a structured candidate; fail closed."""
    if not likely_memory_candidate(task):
        return None
    try:
        response = provider.respond(
            [
                {"role": "system", "content": EXTRACTION_SYSTEM_PROMPT},
                {"role": "user", "content": task},
            ]
        )
    except (ProviderError, OSError, TimeoutError):
        return None
    content = (
        response.get("choices", [{}])[0].get("message", {}).get("content", "")
    )
    return _candidate_from_json(content) if isinstance(content, str) else None


def assistant_name_status(task: str) -> bool:
    """Return whether the task asks if the assistant name was remembered."""
    return bool(ASSISTANT_NAME_STATUS_RE.fullmatch(task.strip()))


__all__ = [
    "MemoryCandidate",
    "assistant_name_status",
    "extract_memory",
    "extract_memory_with_model",
]
