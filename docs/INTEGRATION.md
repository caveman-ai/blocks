# Integrating a coding agent

Adding a harness must be an afternoon, not a project. The design gets there with four layers, each with
one job, and a data-driven profile so that most new harnesses are a config entry rather than code.

```
  harness ──stdin──▶ [dialect: parse] ──▶ [generic protocol] ──▶ [engine] ──▶ [generic protocol] ──▶ [dialect: render] ──stdout──▶ harness
                                                                   ▲
                                              profile: dialect, events, timeout, config path and format
```

## Layer 1: the generic protocol

The binary speaks one normalized JSON contract on `caveman-blocks hook --harness generic`. Every native adapter is a
translation to and from it. Any agent, plugin or wrapper that can run a process and pass JSON can integrate
by speaking this directly, with no code in this repository.

Request:

```json
{ "protocol": 1, "phase": "pre", "harness": "myagent", "session": "abc", "call_id": "t1",
  "cwd": "/repo", "command": "python3 - <<'EOF' ... EOF", "output": null }
```

Response:

```json
{ "protocol": 1, "action": "allow", "reason": "", "hint": "Blocks: json-peek covers this. Next time: caveman-blocks run json-peek --path x.json" }
```

- `phase` is `pre` or `post`. `output` is set only on `post` and only by harnesses that provide it.
- `action` is `allow` in v0; `deny` is reserved (decision 0010). `reason` accompanies a deny. `hint` is one line or empty.
- The response never contains a rewritten command. Decision 0003.
- Unknown fields are ignored on input and never emitted on output. `protocol` is bumped only for a
  breaking change, and the binary answers the previous version for one major release.

## Layer 2: dialects

A dialect is a parser and renderer between a harness's JSON and the generic protocol. There are fewer
dialects than harnesses because several harnesses accept the same shapes:

| Dialect | Used by | Pre-run deny | Pre-run hint | Post-run hint |
|---|---|---|---|---|
| `claude` | Claude Code, Codex CLI, Cursor (third-party format), Copilot (PascalCase form) | `hookSpecificOutput.permissionDecision: "deny"` + `permissionDecisionReason` | `hookSpecificOutput.additionalContext` | `hookSpecificOutput.additionalContext` |
| `cursor` | Cursor native | `permission: "deny"` + `agent_message` | none | `additional_context` |
| `copilot` | Copilot camelCase | `permissionDecision: "deny"` + `permissionDecisionReason` | none | `additionalContext` |
| `gemini` | Gemini CLI | `decision: "deny"` + `reason` | none | `hookSpecificOutput.additionalContext` |
| `agy` | Antigravity CLI | `decision: "deny"` + `reason` | `reason` | none |
| `generic` | anything else | `action` | `hint` | `hint` |

Dialects live in `internal/hook/dialect/<name>` and each is under 150 lines: a struct for the input, a
struct for the output, two functions. Conformance fixtures under `internal/hook/testdata/dialect/<name>/` hold
real request and response pairs taken from the harness docs, so a dialect change that breaks a harness
fails a test here, not in a user's session.

## Layer 3: profiles

A profile is data, embedded in the binary as `internal/hook/profiles.toml`, one table per harness:

```toml
[claude-code]
phase = 1
dialect = "claude"
detect = ["${CLAUDE_CONFIG_DIR:-~/.claude}"]   # a leading ${VAR:-default}: the variable when set
config = "${CLAUDE_CONFIG_DIR:-~/.claude}/settings.json"
config_format = "claude-settings"          # how to merge our entry into the file
pre_event = { name = "PreToolUse", matcher = "Bash" }
post_event = {}                             # empty: pre-run hint is enough
timeout = { value = 5, unit = "s" }
trust_note = "Hooks run after the folder is trusted in an interactive session."

[cursor]
phase = 1
dialect = "cursor"
detect = ["~/.cursor"]
config = "~/.cursor/hooks.json"
config_format = "cursor-hooks"
pre_event = { name = "beforeShellExecution" }
post_event = { name = "afterShellExecution" }
timeout = { value = 5, unit = "s" }
trust_note = "Cursor also loads Claude Code hook files by default; the hook dedupes the double call."
```

The profile drives `hooks install` and `hooks status`: which harnesses are present, which file to
write, which events to register with which matcher and timeout, and which dialect the installed
`caveman-blocks hook --harness <name>` entry speaks. Nothing else reads it. `sync` is existence-driven:
it writes to the instruction files present at the repo root (HOOK.md). `scan` has a fixed reader per
harness in `internal/scan/readers.go`. `export` has fixed targets, `.claude/skills/` and
`.agents/skills/`. Adding a harness that speaks an existing dialect and an existing config format is
one table. A harness with a new
config file shape needs one `config_format` writer, a small function that knows how to insert and remove
our entry idempotently, identified by matching the exact command the installer wrote.

## Layer 4: capability tiers

The engine does not know which harness it serves. The profile's events decide what the user gets: a
harness with a context field on its pre-run event needs only `pre_event`; one without also registers a
`post_event` that replays the pre-run decision.

| Tier | Events | What works | Harnesses | Phase |
|---|---|---|---|---|
| A | `pre_event` only | everything, one event | Claude Code, Codex CLI | 1 |
| B | `pre_event` and `post_event` | everything, two events | Cursor (1), OpenCode (1, plugin file), pi (1, extension file), Copilot CLI (2), Gemini CLI (2) | 1–2 |
| C | none | rules, index, exports; no capture, no hints | Amp, Cline, anything that reads AGENTS.md | always |

Tier C is not a degraded mode to apologize for. It is the passive layer every harness gets, and it is
what makes the repo useful to a teammate who has not installed anything.

## The plugin directory

Claude Code and Codex both load hooks from an installed plugin, and both read the same layout, so
`plugins/caveman-blocks/` packages the `PreToolUse` entry once: `hooks/hooks.json`, a `skills/` entry,
`.claude-plugin/plugin.json` for Claude Code, and `.codex-plugin/plugin.json` for Codex. There is
deliberately no root `plugin.json`: Codex 0.160 loads no hooks from a plugin in the portable Agent
Plugins format (`core-plugins/src/loader.rs`, the `AgentPlugin` branch), only from the legacy manifest. Two marketplace files at the repo root point at it, `.claude-plugin/marketplace.json`
and `.agents/plugins/marketplace.json`, so `claude plugin marketplace add caveman-ai/blocks` and
`codex plugin marketplace add caveman-ai/blocks` both find it. The plugin does not contain the binary:
`hooks/pre-tool-use.sh` forwards stdin to the copy `hooks install` made, then to `caveman-blocks` on
PATH, and answers `{}` when neither exists. agy imports the same plugin and denies on `{}`, so a payload
with its `toolCall` key gets the `agy` dialect, or a plain allow from the shim when there is no binary.
Its command reads the plugin root from `PLUGIN_ROOT` or `CLAUDE_PLUGIN_ROOT`, whichever the harness
exports. For Claude Code and Codex the hook speaks the `claude` dialect, and rule 2 dedupes the double
call when a user has both the plugin and the user-level hook entry. `testdata/e2e/codex-plugin.txtar`
runs the shim under both variables, with an agy payload, and without a binary.

## The OpenCode plugin

OpenCode has no hook file; it loads `.js` plugins from `~/.config/opencode/plugins/` and `.opencode/plugins/`.
`plugins/caveman-blocks/opencode/caveman-blocks.js` is one: `tool.execute.before` on `bash` sends the
generic request to `caveman-blocks hook --harness generic` and keeps the hint by call id, and
`tool.execute.after` appends it to the tool output, since the before-hook has no context field. The
`opencode-plugin` config format writes that file whole with the binary path baked in, its first line the
marker command as a comment; `uninstall` removes the file only when that line is ours. The plugin fails
open at every step. `testdata/e2e/opencode-plugin.txtar` drives it under bun against the real binary.

## The pi extension

pi has no hook file; it loads `.js` extensions from `~/.pi/agent/extensions/` and `.pi/extensions/`.
`plugins/caveman-blocks/pi/caveman-blocks.js` is one: `tool_call` on `bash` sends the generic request
to `caveman-blocks hook --harness generic --phase pre`, and when that produced a hint, `tool_result` sends
the same request with `--phase post`, which replays the decision from `cache/` by `toolCallId` and is
appended to the result's `content`, since `tool_call` has no context field. The `pi-extension` config
format writes that file whole with the binary path baked in, its first line the marker command as a
comment, under `$PI_CODING_AGENT_DIR` when set, else `~/.pi/agent`; `uninstall` removes the file only
when that line is ours. The extension fails open at every step.
`testdata/e2e/pi-extension.txtar` drives it under node against the real binary.

## Plugin shims for Tier C harnesses

Amp and Cline expose plugin APIs rather than file hooks. Moving one to Tier A or B is a shim
of about 20 lines in the harness's plugin language that forwards the call to `caveman-blocks hook
--harness generic` and maps the response. Reference shims will live under `integrations/<harness>/` with their own
conformance fixture. They are optional and separately versioned; the binary never depends on them.

## The checklist for a new harness

1. Read the harness's hook docs. Fill in a profile table. If its JSON matches an existing dialect, stop
   here: open a pull request with the table and a conformance fixture from the docs.
2. If not, write the dialect: two structs, two functions, fixtures.
3. If its config file shape is new, write the `config_format` writer with install, uninstall and status.
4. Add a transcript reader to `internal/scan/readers.go` if transcripts exist and are useful.
5. Run `make e2e`, which replays every conformance fixture through the real binary.
6. Add a row to the table in [HOOK.md](HOOK.md) and the research record with the doc URLs and date.

## What stays out of the adapters

- No decision logic. The engine never branches on the harness name; a harness that needs different
  delivery gets it from its profile's events and its dialect.
- No command rewriting, even where the harness allows it.
- No harness-specific state. The pre-to-post cache in the state dir is keyed by `call_id`, or by hash(session, cwd, command) when the harness gives no id, and shared.
- No network. Adapters read stdin, write stdout, and touch exactly one config file on install.
