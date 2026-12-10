// Caveman Blocks for OpenCode. Forwards each shell call to `caveman-blocks hook --harness generic`
// (docs/INTEGRATION.md, layer 1) and appends the one-line hint to the tool output. Never blocks,
// never rewrites, fails open: without the binary, or on any error, OpenCode runs exactly as it
// would without this file.
//
// Install: `caveman-blocks hooks install --harness opencode` writes this file with the binary path
// baked in, or copy it to ~/.config/opencode/plugins/ or .opencode/plugins/ yourself.
//
// This is the OpenCode 2 shape: a default definition with an id and a setup that registers the
// hooks (https://opencode.ai/docs/build/plugins/migrate-v1). OpenCode 1 read a named export that
// returned the hook map; that module shape no longer loads.
import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";

const INSTALLED = "";

function binary() {
  for (const p of [INSTALLED, process.env.CAVEMAN_BLOCKS_BIN, join(homedir(), ".local/share/caveman-blocks/bin/caveman-blocks" + (process.platform === "win32" ? ".exe" : ""))]) {
    if (p && existsSync(p)) return p;
  }
  return "caveman-blocks"; // PATH; a missing binary is swallowed by hook()
}

function hook(req) {
  try {
    const r = spawnSync(binary(), ["hook", "--harness", "generic"], {
      input: JSON.stringify({ protocol: 1, harness: "opencode", ...req }),
      encoding: "utf8",
      timeout: 5000,
    });
    return r.status === 0 && r.stdout ? JSON.parse(r.stdout).hint || "" : "";
  } catch {
    return "";
  }
}

export default {
  id: "caveman-blocks",
  async setup(ctx) {
    const hints = new Map(); // call id -> hint from the pre phase, delivered after the call
    const directory = typeof ctx.location?.directory === "string" ? ctx.location.directory : undefined;

    await ctx.tool.hook("execute.before", (event) => {
      if (event.tool !== "shell") return;
      const command = String(event.input?.command ?? "");
      const hint = hook({ phase: "pre", session: event.sessionID, call_id: event.id, cwd: event.input?.workdir || directory, command });
      if (hint) hints.set(event.id, hint);
    });

    await ctx.tool.hook("execute.after", (event) => {
      const hint = hints.get(event.id);
      hints.delete(event.id);
      if (!hint || event.status !== "completed" || !event.result) return;
      const result = event.result;
      if (typeof result.content === "string") result.content = `${result.content}\n\n${hint}`;
      else if (Array.isArray(result.content)) result.content = [...result.content, { type: "text", text: hint }];
      else if (typeof result.output === "string") result.output = `${result.output}\n\n${hint}`;
    });
  },
};
