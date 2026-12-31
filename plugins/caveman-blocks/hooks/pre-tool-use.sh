#!/usr/bin/env sh
# Plugin shim (Claude Code, Codex, and agy, which imports it): forward the PreToolUse payload on stdin
# to the caveman-blocks binary.
# The binary is not part of the plugin (hook scripts are not deployed by a web install), so look
# for it where `hooks install` puts it, then on PATH. Without one, answer {} and exit 0: the hook
# must never break a session (docs/HOOK.md, failure policy). agy denies a call answered with {}, so its
# payload, the only one with a toolCall key, gets an explicit allow. Builtins only: PATH may be empty.
empty() {
  while IFS= read -r line || [ -n "$line" ]; do
    case $line in *'"toolCall":'*) echo '{"decision":"allow"}'; return ;; esac
  done
  echo '{}'
}
bin=${CAVEMAN_BLOCKS_BIN:-"$HOME/.local/share/caveman-blocks/bin/caveman-blocks"}
[ -x "$bin" ] || bin=$(command -v caveman-blocks 2>/dev/null) || { empty; exit 0; }
exec "$bin" hook --harness claude
