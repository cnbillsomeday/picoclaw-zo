// Package mcpserver exposes picoclaw's memory, persona and session archive to
// external agents over MCP. It never runs a model: callers bring their own
// tokens, picoclaw only stores and recalls.
package mcpserver

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Agent is one registered caller. V2 stores only a keyed hash of the Bearer
// secret; the plaintext Token field is kept for backward compatibility and
// should be empty on v2 configurations.
type Agent struct {
	Name            string   `json:"name"`
	Token           string   `json:"token,omitempty"`
	TokenHash       string   `json:"token_hash,omitempty"`
	TokenPrefix     string   `json:"token_prefix,omitempty"`
	ExpiresAt       string   `json:"expires_at,omitempty"`
	Revoked         bool     `json:"revoked,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	ReadMainSession *bool    `json:"read_main_session,omitempty"`
	WriteMemory     *bool    `json:"write_memory,omitempty"`
	WriteMood       *bool    `json:"write_mood,omitempty"`
}

// CanReadMainSession reports whether the agent may read the owner's own
// session transcripts. Defaults to true (see the design discussion).
func (a Agent) CanReadMainSession() bool {
	return a.ReadMainSession == nil || *a.ReadMainSession
}

// CanWriteMemory reports whether the agent may append memory cards.
func (a Agent) CanWriteMemory() bool {
	return a.WriteMemory == nil || *a.WriteMemory
}

// CanWriteMood reports whether the agent may record mood events. Off by
// default: mood is the owner's own state, not a shared whiteboard.
func (a Agent) CanWriteMood() bool {
	return a.WriteMood != nil && *a.WriteMood
}

// Allow resolves a scope against the agent's scope list, falling back to the
// legacy boolean for agents configured before scopes existed.
func (a Agent) Allow(scope string, legacy bool) bool {
	if len(a.Scopes) == 0 {
		return legacy
	}
	for _, s := range a.Scopes {
		if s == "*" || s == scope {
			return true
		}
	}
	return false
}

// Expired reports whether the agent's token expiry has passed.
func (a Agent) Expired(now time.Time) bool {
	if strings.TrimSpace(a.ExpiresAt) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(a.ExpiresAt))
	if err != nil {
		return true
	}
	return now.After(t)
}

// Config is read from <workspace>/mcp/config.json.
type Config struct {
	Host        string  `json:"host"`
	Port        int     `json:"port"`
	TokenPepper string  `json:"token_pepper,omitempty"`
	Agents      []Agent `json:"agents"`
}

// DefaultConfig listens on loopback only; no agent is registered.
func DefaultConfig() Config {
	return Config{Host: "127.0.0.1", Port: 18901}
}

// ConfigPath returns the config file location for a workspace.
func ConfigPath(workspace string) string {
	return filepath.Join(workspace, "mcp", "config.json")
}

// HashToken returns the keyed digest stored in Agent.TokenHash. The token is
// high-entropy so a fast keyed hash is sufficient; the pepper keeps a stolen
// config file from being brute-forced offline without it.
func HashToken(pepper, token string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(mac.Sum(nil))
}

// LoadConfig reads the config file; a missing file yields the defaults.
func LoadConfig(workspace string) (Config, error) {
	cfg := DefaultConfig()
	raw, err := os.ReadFile(ConfigPath(workspace))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("mcp: parse %s: %w", ConfigPath(workspace), err)
	}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == 0 {
		cfg.Port = 18901
	}
	seen := map[string]bool{}
	for i := range cfg.Agents {
		a := &cfg.Agents[i]
		a.Name = strings.TrimSpace(a.Name)
		if a.Name == "" {
			return cfg, fmt.Errorf("mcp: agents[%d] has no name", i)
		}
		if a.Name != sanitizeName(a.Name) {
			return cfg, fmt.Errorf("mcp: agent name %q may only contain letters, digits, '.', '_' and '-'", a.Name)
		}
		// "." and ".." survive sanitisation (the alphabet allows dots) but
		// would make sessionsRoot resolve to the workspace root, escaping
		// the sessions-external directory entirely.
		if a.Name == "." || a.Name == ".." {
			return cfg, fmt.Errorf("mcp: agent name %q is not allowed", a.Name)
		}
		if seen[a.Name] {
			return cfg, fmt.Errorf("mcp: duplicate agent name %q", a.Name)
		}
		seen[a.Name] = true
		if strings.TrimSpace(a.Token) == "" && strings.TrimSpace(a.TokenHash) == "" {
			return cfg, fmt.Errorf("mcp: agent %q has no token or token_hash", a.Name)
		}
		if strings.TrimSpace(a.TokenHash) != "" && strings.TrimSpace(cfg.TokenPepper) == "" {
			return cfg, fmt.Errorf("mcp: agent %q has token_hash but config has no token_pepper", a.Name)
		}
		if strings.TrimSpace(a.ExpiresAt) != "" {
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(a.ExpiresAt)); err != nil {
				return cfg, fmt.Errorf("mcp: agent %q has invalid expires_at: %w", a.Name, err)
			}
		}
	}
	return cfg, nil
}

// AgentByTokenConstantTime resolves a Bearer token to its agent without
// leaking token prefix length through early-exit string comparison. Expired
// and revoked agents never authenticate.
func (c Config) AgentByTokenConstantTime(token string) (Agent, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Agent{}, false
	}
	now := time.Now()
	hashed := ""
	if c.TokenPepper != "" {
		hashed = HashToken(c.TokenPepper, token)
	}
	var found Agent
	ok := false
	// Accumulate a per-candidate match flag over a constant walk: every
	// candidate is examined exactly once regardless of input.
	for _, a := range c.Agents {
		if a.Revoked || a.Expired(now) {
			continue
		}
		match := false
		switch {
		case strings.TrimSpace(a.TokenHash) != "" && hashed != "":
			match = subtle.ConstantTimeCompare([]byte(a.TokenHash), []byte(hashed)) == 1
		case strings.TrimSpace(a.Token) != "":
			match = subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) == 1
		}
		if match && !ok {
			found, ok = a, true
		}
	}
	if !ok {
		return Agent{}, false
	}
	return found, true
}

// AgentByToken resolves a Bearer token to its agent.
func (c Config) AgentByToken(token string) (Agent, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Agent{}, false
	}
	now := time.Now()
	hashed := ""
	if c.TokenPepper != "" {
		hashed = HashToken(c.TokenPepper, token)
	}
	for _, a := range c.Agents {
		if a.Revoked || a.Expired(now) {
			continue
		}
		if strings.TrimSpace(a.TokenHash) != "" && hashed != "" && a.TokenHash == hashed {
			return a, true
		}
		if strings.TrimSpace(a.Token) != "" && a.Token == token {
			return a, true
		}
	}
	return Agent{}, false
}
