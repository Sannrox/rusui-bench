package runner

import (
	"encoding/json"
	"fmt"

	"github.com/sannrox/rusui/internal/acp"
	"github.com/sannrox/rusui/internal/guest"
)

// turnTokenEnv names the variable that carries the turn credential. Guests
// that read MCP headers from the environment reference it, so the value never
// lands in argv or a config file.
const turnTokenEnv = "RUSUI_TURN_TOKEN"

// MCPServer is a remote MCP tool server the plane names for the turn.
type MCPServer struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// mcpServers returns the turn's remote MCP servers. In gateway mode every
// server must be the gateway; anything else is refused before the guest
// starts, so a direct connection never opens.
func (a *Assignment) mcpServers() ([]MCPServer, error) {
	if a == nil {
		return nil, nil
	}
	if a.MCPGateway != "" {
		for _, s := range a.MCPServers {
			if s.URL != a.MCPGateway {
				return nil, fmt.Errorf("mcp: direct server %q refused in gateway mode", s.Name)
			}
		}
	}
	return a.MCPServers, nil
}

// authenticated reports whether s receives the turn credential. Only the
// gateway does; a direct server never sees a plane credential.
func (a *Assignment) authenticated(s MCPServer) bool {
	return a.MCPGateway != "" && s.URL == a.MCPGateway
}

// acpMCPServers maps the servers to ACP session/new and session/load entries.
func acpMCPServers(a *Assignment, servers []MCPServer) []any {
	out := make([]any, 0, len(servers))
	for _, s := range servers {
		headers := []acp.HTTPHeader{}
		if a.authenticated(s) {
			headers = append(headers, acp.HTTPHeader{Name: "Authorization", Value: "Bearer " + a.guestToken()})
		}
		out = append(out, acp.MCPServer{Type: "http", Name: s.Name, URL: s.URL, Headers: headers})
	}
	return out
}

// mcpArgv adds the servers to a native guest's command line. The credential
// is referenced by environment variable name only. Claude and Codex get
// them: Claude's can_use_tool request and Codex's tool-call elicitation put
// every tool-server call through the permission fence.
func mcpArgv(a *Assignment, argv []string, servers []MCPServer) []string {
	if len(servers) == 0 {
		return argv
	}
	switch a.Guest {
	case guest.KindClaude:
		return claudeMCPArgv(a, argv, servers)
	case guest.KindCodex:
		return codexMCPArgv(a, argv, servers)
	}
	return argv
}

// codexMCPArgv writes each server as a Codex config override. The approval
// mode is server-wide and no per-tool override is written, so every call to
// every listed tool asks the plane first. Server names match
// ^[a-z0-9][a-z0-9_-]{0,31}$, so they are valid bare TOML keys.
func codexMCPArgv(a *Assignment, argv []string, servers []MCPServer) []string {
	for _, s := range servers {
		prefix := "mcp_servers." + s.Name + "."
		url, _ := json.Marshal(s.URL)
		argv = append(argv, "-c", prefix+"url="+string(url), "-c", prefix+`default_tools_approval_mode="prompt"`)
		if a.authenticated(s) {
			argv = append(argv, "-c", prefix+`bearer_token_env_var="`+turnTokenEnv+`"`)
		}
	}
	return argv
}

func claudeMCPArgv(a *Assignment, argv []string, servers []MCPServer) []string {
	type entry struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers,omitempty"`
	}
	cfg := map[string]map[string]entry{"mcpServers": {}}
	for _, s := range servers {
		e := entry{Type: "http", URL: s.URL}
		if a.authenticated(s) {
			e.Headers = map[string]string{"Authorization": "Bearer ${" + turnTokenEnv + "}"}
		}
		cfg["mcpServers"][s.Name] = e
	}
	raw, _ := json.Marshal(cfg)
	return append(argv, "--mcp-config", string(raw))
}
