package provider

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestClaudeLoopDropsTranscriptBodies(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }()
		for range 50 {
			_, _ = fmt.Fprintf(pw, `{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}`+"\n", strings.Repeat("x", 200))
		}
		_, _ = fmt.Fprintln(pw, `{"type":"result","session_id":"sess-1"}`)
	}()
	observed := 0
	res, err := readProviderLoop(bufio.NewReader(pr), io.Discard, "sess-1", nil, "claude", func(Event) { observed++ })
	if err != nil {
		t.Fatal(err)
	}
	if res.Cursor != "sess-1" {
		t.Fatalf("cursor %q", res.Cursor)
	}
	if len(res.Events) != 0 {
		t.Fatalf("claude host keeps Cursor only, events %+v", res.Events)
	}
	if observed != 50 {
		t.Fatalf("observed %d transcript events, want 50", observed)
	}
}

// A numeric JSON-RPC request id must come back numeric, not as a quoted
// string: a mismatched id type is an invalid reply under the spec and
// providers that compare ids by raw value would never match it.
func TestPermissionReplyEchoesNumericIDUnchanged(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		method string
	}{
		{"grok", "session/request_permission"},
		{"codex", "item/commandExecution/requestApproval"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			pr, pw := io.Pipe()
			go func() {
				defer func() { _ = pw.Close() }()
				_, _ = fmt.Fprintf(pw, `{"id":7,"method":%q,"params":{"options":[{"id":"allow-once"},{"id":"reject-once"}]}}`+"\n", tc.method)
				_, _ = fmt.Fprintln(pw, `{"method":"turn/completed"}`)
			}()
			var out strings.Builder
			decide := func(options []Option, raw json.RawMessage) (string, bool) {
				return "reject-once", false
			}
			if _, err := readProviderLoop(bufio.NewReader(pr), &out, "", decide, tc.kind, nil); err != nil {
				t.Fatal(err)
			}
			line, _, _ := strings.Cut(out.String(), "\n")
			var reply struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.Unmarshal([]byte(line), &reply); err != nil {
				t.Fatalf("decode reply %q: %v", line, err)
			}
			if string(reply.ID) != "7" {
				t.Fatalf("permission reply id = %s, want numeric 7 echoed unchanged", reply.ID)
			}
		})
	}
}

func TestCodexNetworkApprovalDoesNotInheritExecuteGrant(t *testing.T) {
	var out strings.Builder
	called := false
	event, err := answerCodexRequest(&out, map[string]any{"id": 7, "method": "item/commandExecution/requestApproval", "params": map[string]any{"networkApprovalContext": map[string]string{"host": "example.com", "protocol": "https"}}}, func([]Option, json.RawMessage) (string, bool) { called = true; return "accept", true })
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result struct {
			Decision string `json:"decision"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out.String()), &reply); err != nil {
		t.Fatal(err)
	}
	if called || event.OptionID != "decline" || reply.Result.Decision != "decline" {
		t.Fatal("network approval inherited execution grant")
	}
}

func codexElicitation(meta map[string]any, extra map[string]any) map[string]any {
	params := map[string]any{"threadId": "t", "serverName": "docs", "mode": "form", "message": "Allow?", "requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}}, "_meta": meta}
	for k, v := range extra {
		params[k] = v
	}
	return map[string]any{"id": 9, "method": "mcpServer/elicitation/request", "params": params}
}

func TestCodexToolServerApprovalBindsNameAndArguments(t *testing.T) {
	for _, allow := range []bool{true, false} {
		var out strings.Builder
		var seen struct {
			ToolName string         `json:"toolName"`
			Kind     string         `json:"kind"`
			RawInput map[string]any `json:"rawInput"`
		}
		var offered []Option
		msg := codexElicitation(map[string]any{"codex_approval_kind": "mcp_tool_call", "persist": []string{"session", "always"}, "tool_name": "write", "tool_params": map[string]any{"path": "a"}}, nil)
		event, err := answerCodexRequest(&out, msg, func(o []Option, raw json.RawMessage) (string, bool) {
			offered = o
			_ = json.Unmarshal(raw, &seen)
			return "accept", allow
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "decline"
		if allow {
			want = "accept"
		}
		var reply struct {
			ID     int `json:"id"`
			Result struct {
				Action  string `json:"action"`
				Content any    `json:"content"`
				Meta    any    `json:"_meta"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(out.String()), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.ID != 9 || reply.Result.Action != want || reply.Result.Content != nil || reply.Result.Meta != nil || event.OptionID != want {
			t.Fatalf("allow=%v reply %s event %+v", allow, out.String(), event)
		}
		if seen.ToolName != "mcp__docs__write" || seen.Kind != "other" || seen.RawInput["path"] != "a" || len(offered) != 2 {
			t.Fatalf("gate saw %+v options %v", seen, offered)
		}
	}
}

func TestCodexElicitationDeclinedWithoutAsking(t *testing.T) {
	approval := func(m map[string]any) map[string]any {
		m["codex_approval_kind"] = "mcp_tool_call"
		return m
	}
	for name, msg := range map[string]map[string]any{
		"form for data":             codexElicitation(map[string]any{}, nil),
		"no meta":                   codexElicitation(nil, nil),
		"url":                       codexElicitation(nil, map[string]any{"mode": "url", "url": "https://example.com", "elicitationId": "e"}),
		"other approval kind":       codexElicitation(map[string]any{"codex_approval_kind": "browser_auth", "tool_name": "x", "tool_params": map[string]any{}}, nil),
		"no tool name":              codexElicitation(approval(map[string]any{"tool_params": map[string]any{}}), nil),
		"no arguments":              codexElicitation(approval(map[string]any{"tool_name": "write"}), nil),
		"arguments not json object": codexElicitation(approval(map[string]any{"tool_name": "write", "tool_params": "a"}), nil),
		"no server":                 codexElicitation(approval(map[string]any{"tool_name": "write", "tool_params": map[string]any{}}), map[string]any{"serverName": ""}),
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			event, err := answerCodexRequest(&out, msg, func([]Option, json.RawMessage) (string, bool) {
				t.Fatal("gate consulted")
				return "accept", true
			})
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Result struct {
					Action string `json:"action"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(out.String()), &reply); err != nil {
				t.Fatal(err)
			}
			if reply.Result.Action != "decline" || event.Kind != "permission" || event.OptionID != "decline" {
				t.Fatalf("reply %s event %+v", out.String(), event)
			}
		})
	}
}
