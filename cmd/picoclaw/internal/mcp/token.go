package mcp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/pkg/fish"
	"github.com/afjcjsbx/picoclaw/pkg/mcpserver"
)

var allowedScopes = map[string]bool{
	"*":              true,
	"profile:read":   true,
	"memory:read":    true,
	"memory:write":   true,
	"sessions:read":  true,
	"sessions:write": true,
	"mood:write":     true,
}

func newTokenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Issue, revoke and list MCP memory access tokens",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newTokenIssueCommand(), newTokenRevokeCommand(), newTokenListCommand())
	return cmd
}

func mcpWorkspace(dir string) string {
	ws := strings.TrimSpace(dir)
	if ws == "" {
		ws = fish.WorkspacePath()
	}
	return ws
}

func loadRawMCPConfig(ws string) (mcpserver.Config, error) {
	cfg := mcpserver.DefaultConfig()
	raw, err := os.ReadFile(mcpserver.ConfigPath(ws))
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", mcpserver.ConfigPath(ws), err)
	}
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == 0 {
		cfg.Port = 18901
	}
	return cfg, nil
}

func saveMCPConfig(ws string, cfg mcpserver.Config) error {
	dir := filepath.Join(ws, "mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".config.json.tmp")
	if err := os.WriteFile(tmp, append(body, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, mcpserver.ConfigPath(ws))
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newTokenIssueCommand() *cobra.Command {
	var dir, name, scopes string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "Issue a token (prints it once; only the hash is stored)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws := mcpWorkspace(dir)
			name = strings.TrimSpace(name)
			if name == "" {
				return fmt.Errorf("--name is required")
			}
			list := []string{}
			for _, s := range strings.Split(scopes, ",") {
				s = strings.TrimSpace(s)
				if s == "" {
					continue
				}
				if !allowedScopes[s] {
					return fmt.Errorf("unknown scope %q", s)
				}
				list = append(list, s)
			}
			if len(list) == 0 {
				return fmt.Errorf("--scopes is required (e.g. memory:read,memory:write,sessions:read,sessions:write,profile:read)")
			}
			cfg, err := loadRawMCPConfig(ws)
			if err != nil {
				return err
			}
			if strings.TrimSpace(cfg.TokenPepper) == "" {
				pepper, err := randomHex(32)
				if err != nil {
					return err
				}
				cfg.TokenPepper = pepper
			}
			prefix, err := randomHex(4)
			if err != nil {
				return err
			}
			secret, err := randomHex(24)
			if err != nil {
				return err
			}
			token := "mcp_" + prefix + "_" + secret
			expires := ""
			if ttl > 0 {
				expires = time.Now().Add(ttl).UTC().Format(time.RFC3339)
			}
			found := false
			for i := range cfg.Agents {
				if cfg.Agents[i].Name == name {
					cfg.Agents[i].Token = ""
					cfg.Agents[i].TokenHash = mcpserver.HashToken(cfg.TokenPepper, token)
					cfg.Agents[i].TokenPrefix = prefix
					cfg.Agents[i].ExpiresAt = expires
					cfg.Agents[i].Revoked = false
					cfg.Agents[i].Scopes = list
					found = true
					break
				}
			}
			if !found {
				cfg.Agents = append(cfg.Agents, mcpserver.Agent{
					Name:        name,
					TokenHash:   mcpserver.HashToken(cfg.TokenPepper, token),
					TokenPrefix: prefix,
					ExpiresAt:   expires,
					Scopes:      list,
				})
			}
			if err := saveMCPConfig(ws, cfg); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "agent: %s\nscopes: %s\nexpires: %s\ntoken (shown once): %s\nconfig: %s\n",
				name, strings.Join(list, ","), firstNonEmpty(expires, "never"), token, mcpserver.ConfigPath(ws))
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "workspace directory (default $PICOCLAW_HOME/workspace)")
	cmd.Flags().StringVar(&name, "name", "", "agent name")
	cmd.Flags().StringVar(&scopes, "scopes", "profile:read,memory:read,memory:write,sessions:read,sessions:write", "comma-separated scopes")
	cmd.Flags().DurationVar(&ttl, "ttl", 720*time.Hour, "token lifetime (0 = never expires)")
	return cmd
}

func newTokenRevokeCommand() *cobra.Command {
	var dir, name string
	cmd := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke an agent's token immediately",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws := mcpWorkspace(dir)
			name = strings.TrimSpace(name)
			if name == "" {
				return fmt.Errorf("--name is required")
			}
			cfg, err := loadRawMCPConfig(ws)
			if err != nil {
				return err
			}
			for i := range cfg.Agents {
				if cfg.Agents[i].Name == name {
					cfg.Agents[i].Revoked = true
					if err := saveMCPConfig(ws, cfg); err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "revoked: %s\n", name)
					return nil
				}
			}
			return fmt.Errorf("agent %q not found", name)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "workspace directory")
	cmd.Flags().StringVar(&name, "name", "", "agent name")
	return cmd
}

func newTokenListCommand() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List agents, token prefixes, expiry and scopes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws := mcpWorkspace(dir)
			cfg, err := loadRawMCPConfig(ws)
			if err != nil {
				return err
			}
			if len(cfg.Agents) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no agents configured")
				return nil
			}
			names := make([]string, 0, len(cfg.Agents))
			for _, a := range cfg.Agents {
				names = append(names, a.Name)
			}
			sort.Strings(names)
			for _, n := range names {
				for _, a := range cfg.Agents {
					if a.Name != n {
						continue
					}
					state := "active"
					if a.Revoked {
						state = "revoked"
					} else if a.Expired(time.Now()) {
						state = "expired"
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%s  prefix=%s  state=%s  expires=%s  scopes=%s\n",
						a.Name, firstNonEmpty(a.TokenPrefix, "-"), state,
						firstNonEmpty(a.ExpiresAt, "never"), strings.Join(a.Scopes, ","))
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "workspace directory")
	return cmd
}

func firstNonEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
