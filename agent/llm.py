"""OpenAI-compatible Chat Completions client with retry and model fallback.

The transport intentionally uses only the Python standard library. The
provider speaks the OpenAI-compatible HTTP protocol without depending on a
vendor SDK, so the Agent Runtime stays portable across hosted and local
providers.

Retry policy (per model): up to RETRY_ATTEMPTS on 429/503 or when the error
text carries a known "busy" marker, with linear backoff. On 503, or when
attempts run out, switch to the next model in the fallback list. The provider
remembers the model that answered and uses it next time.
"""

from __future__ import annotations

import json
import time
from collections.abc import Callable, Iterable, Sequence
from dataclasses import dataclass
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

RETRY_ATTEMPTS = 3
RETRY_DELAY_SECONDS = 2.0
RETRY_STATUSES = frozenset({429, 503})
RETRY_MARKERS = ("UNAVAILABLE", "high demand")

Log = Callable[[str], None]
Sleep = Callable[[float], None]


class ModelCancelled(Exception):
    """The run stopped before another model request could start."""


class ConfigError(Exception):
    """A required setting is missing."""


class ProviderError(Exception):
    """An HTTP or protocol error returned by the model provider."""

    def __init__(self, message: str, *, status_code: int | None = None) -> None:
        super().__init__(message)
        self.status_code = status_code


@dataclass(frozen=True)
class HttpClient:
    """Small JSON client for OpenAI-compatible Chat Completions endpoints."""

    api_key: str
    base_url: str
    timeout_seconds: float = 120.0

    def chat_completions_create(self, **body: Any) -> dict[str, Any]:
        endpoint = self.base_url.rstrip("/") + "/chat/completions"
        payload = json.dumps(body, ensure_ascii=False).encode("utf-8")
        request = Request(
            endpoint,
            data=payload,
            headers={
                "Authorization": f"Bearer {self.api_key}",
                "Content-Type": "application/json",
                "Accept": "application/json",
            },
            method="POST",
        )
        try:
            with urlopen(request, timeout=self.timeout_seconds) as response:
                raw = response.read()
        except HTTPError as error:
            detail = error.read().decode("utf-8", errors="replace")
            raise ProviderError(
                f"Provider returned HTTP {error.code}: {detail[:1000]}",
                status_code=error.code,
            ) from error
        except (URLError, TimeoutError, OSError) as error:
            raise ProviderError(
                f"Provider connection failed: {error}"
            ) from error

        try:
            parsed = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as error:
            raise ProviderError("Provider returned invalid JSON.") from error
        if not isinstance(parsed, dict):
            raise ProviderError("Provider returned a non-object JSON response.")
        return parsed


class _Completions:
    def __init__(self, client: HttpClient) -> None:
        self._client = client

    def create(self, **request: Any) -> dict[str, Any]:
        return self._client.chat_completions_create(**request)


class _Chat:
    def __init__(self, client: HttpClient) -> None:
        self.completions = _Completions(client)


class _CompatibleClient:
    def __init__(self, api_key: str, base_url: str) -> None:
        self.chat = _Chat(HttpClient(api_key, base_url))


def status_of(error: BaseException) -> int | None:
    status = getattr(error, "status_code", None)
    return status if isinstance(status, int) else None


def is_retryable(error: BaseException) -> bool:
    if status_of(error) in RETRY_STATUSES:
        return True
    text = str(error)
    return any(marker in text for marker in RETRY_MARKERS)


def unique(values: Iterable[object]) -> list[str]:
    seen: list[str] = []
    for value in values:
        if isinstance(value, str) and value and value not in seen:
            seen.append(value)
    return seen


def require_setting(value: object, name: str) -> str:
    text = value.strip() if isinstance(value, str) else ""
    if text:
        return text
    raise ConfigError(f"{name} is not set. Set it in config.py.")


def create_with_retry(
    client: Any,
    body: dict[str, Any],
    models: Sequence[str],
    log: Log,
    sleep: Sleep = time.sleep,
    *,
    stop: Callable[[], bool] | None = None,
) -> tuple[Any, str]:
    """Call chat.completions.create; return (response, model that answered)."""

    def check_stop() -> None:
        if stop is not None and stop():
            raise ModelCancelled

    last_error: BaseException | None = None

    for index, model in enumerate(models):
        next_model = models[index + 1] if index + 1 < len(models) else None
        request = {**body, "model": model}

        for attempt in range(1, RETRY_ATTEMPTS + 1):
            check_stop()
            try:
                response = client.chat.completions.create(**request)
                return response, model
            except Exception as error:
                check_stop()
                last_error = error
                if not is_retryable(error):
                    raise
                status = status_of(error) or 503
                last_attempt = attempt == RETRY_ATTEMPTS
                if next_model and (last_attempt or status == 503):
                    switch = f"{model} -> {next_model}"
                    log(f"model busy ({status}); switching {switch}")
                    break
                if last_attempt:
                    raise
                wait = RETRY_DELAY_SECONDS * attempt
                retry = f"{attempt}/{RETRY_ATTEMPTS - 1}"
                log(f"model busy ({status}); retry {retry} in {wait:g}s")
                if stop is None:
                    sleep(wait)
                else:
                    # The stop predicate also covers transport disconnects.
                    while wait > 0:
                        check_stop()
                        delay = min(wait, 0.05)
                        sleep(delay)
                        wait -= delay

    if last_error is not None:
        raise last_error
    raise RuntimeError("Model request failed after retries.")


class Provider:
    """Stateful wrapper: current model plus fallbacks over one client."""

    def __init__(
        self,
        *,
        model: str,
        fallbacks: Sequence[str] = (),
        client: Any,
        log: Log = print,
        sleep: Sleep = time.sleep,
    ) -> None:
        self.model = model
        self.fallbacks = list(fallbacks)
        self._client = client
        self._log = log
        self._sleep = sleep

    def for_run(self, model: str) -> Provider:
        """Share the transport, never the mutable model selection."""
        return Provider(
            model=model or self.model,
            fallbacks=self.fallbacks,
            client=self._client,
            log=self._log,
            sleep=self._sleep,
        )

    def respond(
        self,
        messages: Sequence[dict[str, Any]],
        tools: Sequence[dict[str, Any]] | None = None,
        *,
        stop: Callable[[], bool] | None = None,
    ) -> Any:
        body: dict[str, Any] = {"messages": list(messages)}
        if tools:
            body["tools"] = list(tools)
            body["tool_choice"] = "auto"
        models = unique([self.model, *self.fallbacks])
        response, model = create_with_retry(
            self._client, body, models, self._log, self._sleep, stop=stop
        )
        self.model = model
        return response


def create_provider(
    settings: Any | None = None,
    *,
    log: Log = print,
    client: Any | None = None,
    sleep: Sleep = time.sleep,
) -> Provider:
    """Build a Provider from a settings object (default: the config module).

    Settings attributes: API_KEY, BASE_URL, MODEL, FALLBACK_MODELS.
    """
    if settings is None:
        from importlib import import_module

        settings = import_module("config")

    api_key = require_setting(getattr(settings, "API_KEY", None), "API_KEY")
    base_url = require_setting(getattr(settings, "BASE_URL", None), "BASE_URL")
    model = require_setting(getattr(settings, "MODEL", None), "MODEL")
    fallbacks = unique(getattr(settings, "FALLBACK_MODELS", None) or [])

    if client is None:
        client = _CompatibleClient(api_key=api_key, base_url=base_url)

    return Provider(
        model=model, fallbacks=fallbacks, client=client, log=log, sleep=sleep
    )
