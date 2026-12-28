"""Run shell commands and executables for tools; format their output.

Output format is stable so the model can parse it:

    exit_code: <n | timeout>
    stdout:
    ...
    stderr:
    ...

Empty sections are omitted. Long output keeps its head and tail.
"""

from __future__ import annotations

import os
import shutil
import signal
import subprocess
import sys
from collections.abc import Sequence
from pathlib import Path, PureWindowsPath

from agent.textfile import truncate_middle

IS_WINDOWS = os.name == "nt"
DEFAULT_TIMEOUT = 30.0
MAX_TIMEOUT = 600.0
MAX_OUTPUT_BYTES = 4 * 1024 * 1024

# Keep child processes non-interactive and their output plain.
QUIET_ENV = {
    "GIT_TERMINAL_PROMPT": "0",
    "GIT_PAGER": "cat",
    "PAGER": "cat",
    "TERM": "dumb",
    "NO_COLOR": "1",
    "PYTHONUNBUFFERED": "1",
}


def shell_executable() -> str | None:
    """Return a shell executable that Windows can launch directly.

    MSYS shells may report POSIX paths such as ``/usr/bin/bash``.  Those
    paths are valid inside MSYS, but Python's native Windows process API
    cannot launch them reliably.  Prefer a native Git-for-Windows binary
    when available, then fall back to the normal PATH lookup.
    """
    if IS_WINDOWS:
        candidates = [
            os.path.join(
                os.environ.get("PROGRAMFILES", ""), "Git", "bin", "bash.exe"
            ),
            os.path.join(
                os.environ.get("PROGRAMW6432", ""), "Git", "bin", "bash.exe"
            ),
            os.path.join(
                os.environ.get("LOCALAPPDATA", ""),
                "Programs",
                "Git",
                "bin",
                "bash.exe",
            ),
            shutil.which("bash.exe"),
            shutil.which("sh.exe"),
        ]
        for candidate in candidates:
            if (
                candidate
                and Path(candidate).is_absolute()
                and Path(candidate).is_file()
            ):
                return candidate
        return None
    return shutil.which("bash") or shutil.which("sh")


def _decode(data: bytes) -> str:
    return data[:MAX_OUTPUT_BYTES].decode("utf-8", errors="replace")


def format_result(exit_code: int | str, stdout: str, stderr: str) -> str:
    blocks = [f"exit_code: {exit_code}"]
    if stdout.strip():
        blocks.append(f"stdout:\n{stdout.rstrip()}")
    if stderr.strip():
        blocks.append(f"stderr:\n{stderr.rstrip()}")
    return truncate_middle("\n".join(blocks))


def _kill_tree(process: subprocess.Popen[bytes]) -> None:
    try:
        if sys.platform == "win32":
            subprocess.run(
                ["taskkill", "/PID", str(process.pid), "/T", "/F"],
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                check=False,
            )
            if process.poll() is None:
                process.kill()
            process.wait()
        elif hasattr(os, "killpg"):
            os.killpg(process.pid, signal.SIGKILL)
        else:  # pragma: no cover - non-POSIX
            process.kill()
    except ProcessLookupError:
        pass


def _run(
    argv: Sequence[str] | str,
    *,
    cwd: Path,
    timeout: float,
    shell: bool,
) -> str:
    env = {**os.environ, **QUIET_ENV}
    flags = 0
    if sys.platform == "win32":
        flags = subprocess.CREATE_NEW_PROCESS_GROUP
    try:
        process = subprocess.Popen(
            argv,
            cwd=cwd,
            env=env,
            shell=shell,
            executable=shell_executable() if shell else None,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            creationflags=flags,
            start_new_session=sys.platform != "win32",
        )
    except OSError as error:
        return format_result("error", "", str(error))

    try:
        out, err = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        _kill_tree(process)
        out, err = process.communicate()
        notice = f"Command exceeded the {timeout:g} second timeout."
        stderr = f"{_decode(err)}\n{notice}".strip()
        return format_result("timeout", _decode(out), stderr)
    except BaseException:  # Ctrl-C and friends: do not orphan the child
        _kill_tree(process)
        process.wait()
        raise

    return format_result(process.returncode, _decode(out), _decode(err))


def run_command(
    command: str, cwd: Path, timeout: float = DEFAULT_TIMEOUT
) -> str:
    """Run `command` through the shell with `cwd` as working directory."""
    if IS_WINDOWS:
        executable = shell_executable()
        if (
            executable is not None
            and PureWindowsPath(executable).name.lower() != "cmd.exe"
        ):
            return _run(
                [executable, "-c", command],
                cwd=cwd,
                timeout=timeout,
                shell=False,
            )
    return _run(command, cwd=cwd, timeout=timeout, shell=True)


def run_file(
    argv: Sequence[str], cwd: Path, timeout: float = DEFAULT_TIMEOUT
) -> str:
    """Run an executable with arguments, no shell involved."""
    return _run(list(argv), cwd=cwd, timeout=timeout, shell=False)
