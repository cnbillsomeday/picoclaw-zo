package ourchat

import (
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestDecodeA2ASettingsDefaults(t *testing.T) {
	bc := &config.Channel{
		Enabled: true,
		Type:    channelTypeA2A,
		Settings: config.RawNode(`{
			"base_url": "https://a2a.example.com",
			"agent_slug": "alice",
			"token": "secret-token",
			"notify_mode": "Reply"
		}`),
	}
	settings, err := decodeA2ASettings(bc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if settings.BaseURL != "https://a2a.example.com" || settings.AgentSlug != "alice" {
		t.Fatalf("unexpected identity: %+v", settings)
	}
	if !settings.SignEnabled() {
		t.Fatal("sign must default to true")
	}
	if !settings.RequireSignEnabled() {
		t.Fatal("require_sign must default to true")
	}
	if got := settings.GetNotifyMode(); got != "reply" {
		t.Fatalf("notify mode = %q", got)
	}
	if got := settings.GetInboundRetry(); got != time.Minute {
		t.Fatalf("retry = %s", got)
	}
	if got := settings.GetInboundMaxAttempts(); got != 3 {
		t.Fatalf("max attempts = %d", got)
	}
}

func TestDecodeA2ASettingsOverrides(t *testing.T) {
	bc := &config.Channel{
		Enabled: true,
		Type:    channelTypeA2A,
		Settings: config.RawNode(`{
			"sign": false,
			"require_sign": false,
			"inbound_retry_sec": 5,
			"inbound_max_attempts": 1,
			"notify_max_chars": 99
		}`),
	}
	settings, err := decodeA2ASettings(bc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if settings.SignEnabled() || settings.RequireSignEnabled() {
		t.Fatal("explicit false overrides were ignored")
	}
	if settings.GetInboundRetry() != 5*time.Second || settings.GetInboundMaxAttempts() != 1 {
		t.Fatalf("overrides not applied: %+v", settings)
	}
	if settings.GetNotifyMaxChars() != 99 {
		t.Fatalf("notify chars = %d", settings.GetNotifyMaxChars())
	}
}

func TestDecodeA2ASettingsEnvOverrides(t *testing.T) {
	t.Setenv("PICOCLAW_CHANNELS_A2A_BASE_URL", "http://127.0.0.1:21220")
	t.Setenv("PICOCLAW_CHANNELS_A2A_AGENT_SLUG", "env-alice")
	t.Setenv("PICOCLAW_CHANNELS_A2A_TOKEN", "env-token")
	t.Setenv("PICOCLAW_CHANNELS_A2A_KEY_FILE", "/tmp/env.seed")

	bc := &config.Channel{
		Enabled:  true,
		Type:     channelTypeA2A,
		Settings: config.RawNode(`{"base_url":"https://file.example","agent_slug":"file-alice","token":"file-token"}`),
	}
	settings, err := decodeA2ASettings(bc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if settings.BaseURL != "http://127.0.0.1:21220" || settings.AgentSlug != "env-alice" ||
		settings.Token != "env-token" || settings.KeyFile != "/tmp/env.seed" {
		t.Fatalf("env overrides not applied: %+v", settings)
	}
}
