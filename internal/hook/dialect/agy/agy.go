// Package agy is the dialect for the Antigravity CLI's hook JSON
// (docs/research/harness-hooks-2026-10-03.md).
package agy

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/caveman-ai/blocks/internal/hook/protocol"
)

type input struct {
	HookEventName  string `json:"hookEventName"`
	ConversationID string `json:"conversationId"`
	Cwd            string `json:"cwd"`
	ToolCall       struct {
		ID   string `json:"id"`
		Args struct {
			CommandLine string `json:"CommandLine"`
		} `json:"args"`
	} `json:"toolCall"`
}

// preOutput always carries a decision: agy 1.5.21 denies a call whose answer has none. "allow" leaves
// agy's own permission checks in place; "auto_approve" would skip its prompt.
type preOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// Sent reports whether stdin is an agy payload. Only agy has a toolCall key, and quotes inside a JSON
// string are escaped, so a command that mentions the key does not match. A cut payload still does.
func Sent(stdin []byte) bool { return bytes.Contains(stdin, []byte(`"toolCall":`)) }

// Parse reads a PreToolUse or PostToolUse payload.
func Parse(stdin []byte) (protocol.Request, error) {
	var in input
	if err := json.Unmarshal(stdin, &in); err != nil {
		return protocol.Request{}, fmt.Errorf("agy: %w", err)
	}
	r := protocol.Request{Protocol: protocol.Version, Session: in.ConversationID, CallID: in.ToolCall.ID,
		Cwd: in.Cwd, Command: in.ToolCall.Args.CommandLine}
	switch in.HookEventName {
	case "PreToolUse":
		r.Phase = "pre"
	case "PostToolUse":
		r.Phase = "post"
	default:
		return protocol.Request{}, fmt.Errorf("agy: hookEventName %q", in.HookEventName)
	}
	return r, nil
}

// Render allows the pre-run call with the hint as its reason. PostToolUse can only replace the tool's
// output, so it answers `{}`, which leaves the output alone.
func Render(resp protocol.Response, phase string) ([]byte, error) {
	if phase == "post" {
		return []byte("{}"), nil
	}
	return json.Marshal(preOutput{Decision: resp.Action, Reason: resp.Hint})
}
