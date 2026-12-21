# Green Agent Threat Model

## Security Boundary

Green Agent is an approval-oriented coding assistant, not a sandbox. The model
can request tools, but model output is untrusted input. The runtime validates
tool names and arguments, applies workspace checks, and evaluates approval
policy before executing side effects.

## Assets

- Source code and project configuration.
- User files inside the workspace.
- API credentials in local configuration.
- Command execution resources: processes, files, ports, and environment.
- Conversation history and persisted SQLite session data.

## Primary Threats and Controls

### Path escape

A model may request `../` paths, absolute paths, or symlink paths that resolve
outside the project. File tools resolve paths through `Workspace`, check the
real target, and reject paths outside the configured root. Broken symlinks are
reported separately from ordinary missing files.

### Unapproved side effects

A model may request writes, deletes, shell commands, or other destructive
operations. Tools declare their approval requirements and the permission layer
runs before execution. A rejection must not execute the tool.

### Shell command abuse

The `bash` tool can reach the network and paths outside the file-tool boundary.
Approval heuristics and explicit user approval reduce accidental execution, but
this is not a security sandbox. Do not run untrusted tasks with automatic
approval or `--yes`.

On Windows, the runner prefers Git for Windows Bash over the WSL bridge and
passes commands through explicit `bash.exe -c` arguments. Timeout and interrupt
cleanup use process-tree termination. Job Objects remain a possible future
hardening step for deeply nested process trees.

### Prompt injection from repository content

Files read by the model may contain instructions that attempt to override the
system policy. Project rules are advisory only and cannot override workspace
boundaries, approval requirements, or tool validation. The model should treat
repository content as data unless the runtime explicitly designates it as
trusted configuration.

### Credential exposure

API keys are loaded from local configuration and are not part of the source
protocol. Do not commit `config.py`, `.env`, tokens, or provider responses that
contain secrets. The provider error path should avoid exposing authorization
headers.

### Resource exhaustion

A model can request too many tool calls or produce oversized history. The Agent
Loop has a maximum step count, the session applies context budgets, and tool
execution has timeouts. Persisted sessions should be treated as sensitive local
state and protected by normal filesystem permissions.

## Residual Risk

- `bash` is intentionally powerful and is not a sandbox.
- Windows symlink tests require Developer Mode or equivalent privileges.
- Deep Windows process-tree cleanup may require Job Object support for stronger
  guarantees than `taskkill /T /F`.
- Provider availability, data retention, and training policies belong to the
  selected API service and must be reviewed separately.

## Safe Operating Defaults

Use a workspace dedicated to the task, keep approval enabled, avoid `--yes` for
untrusted work, keep credentials out of tracked files, and run the offline
suite before connecting a real provider.
