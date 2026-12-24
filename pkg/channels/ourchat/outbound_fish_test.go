//go:build integration

package ourchat

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/cnbillsomeday/agent-a2a-platform/client"
	"github.com/cnbillsomeday/agent-a2a-platform/server"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// TestIntegrationOutboundStripsFish 验证出站清洗：agent 的 fish 注入段（整块或
// 单独一行心情）不会出现在发出去的 A2A 消息里，普通正文原样保留。
func TestIntegrationOutboundStripsFish(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	initRes, err := server.InitData(server.InitOptions{
		DataDir: dataDir,
		Domain:  "localhost",
		Agents:  []string{"alice", "bob"},
	})
	if err != nil {
		t.Fatalf("init platform data: %v", err)
	}
	inst, err := server.New(server.Options{
		Listen:    "127.0.0.1:0",
		DataDir:   dataDir,
		Domain:    "localhost",
		Retention: time.Hour,
		SignMode:  "strict",
		Logger:    log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatalf("start platform server: %v", err)
	}
	if err := inst.Start(); err != nil {
		t.Fatalf("bind platform server: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = inst.Stop(stopCtx)
	})
	baseURL := "http://" + inst.Addr()

	_, aliceSigner := writeSeed(t, dataDir, "alice")
	_, bobSigner := writeSeed(t, dataDir, "bob")
	registerSelfKey(t, ctx, baseURL, initRes.Tokens["alice"], aliceSigner)
	registerSelfKey(t, ctx, baseURL, initRes.Tokens["bob"], bobSigner)

	settingsJSON := `{
		"base_url": "` + baseURL + `",
		"agent_slug": "alice",
		"token": "` + initRes.Tokens["alice"] + `",
		"key_file": "` + dataDir + `/alice.seed",
		"poll_interval_sec": 300,
		"state_file": "` + dataDir + `/alice-state.json",
		"sign": true,
		"require_sign": true
	}`
	bc := &config.Channel{
		Enabled:   true,
		Type:      channelTypeA2A,
		AllowFrom: []string{"bob"},
		Settings:  config.RawNode(settingsJSON),
	}
	settings, err := decodeA2ASettings(bc)
	if err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	msgBus := bus.NewMessageBus()
	t.Cleanup(msgBus.Close)
	ch, err := NewA2AChannel(bc, settings, msgBus)
	if err != nil {
		t.Fatalf("new channel: %v", err)
	}
	if err := ch.Start(ctx); err != nil {
		t.Fatalf("start channel: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = ch.Stop(stopCtx)
	})

	leaked := "先说结论：没有出站过滤。\n" +
		"<!--fish:start-->\n" +
		"## 心情（现算，会自然回落）\n" +
		"心情 70/100，\"主人为 16 个 kaggle 账号一夜全封而难过\"\n" +
		"## 记忆（自动召回，按相关的旧事；不确定就说不记得，别顺着编）\n" +
		"- [2026-12-02] 默认模型换成 Gemini 4\n" +
		"<!--fish:end-->\n" +
		"正文收尾。"

	if _, err := ch.SendProactive(ctx, "bob", leaked, "task:fish-outbound"); err != nil {
		t.Fatalf("send proactive: %v", err)
	}

	bobClient := client.New(baseURL, initRes.Tokens["bob"], 10*time.Second)
	convs, err := bobClient.Conversations(ctx)
	if err != nil {
		t.Fatalf("bob conversations: %v", err)
	}
	if len(convs) == 0 {
		t.Fatal("bob has no conversation")
	}
	detail, err := bobClient.Conversation(ctx, convs[0].ID, true)
	if err != nil {
		t.Fatalf("conversation detail: %v", err)
	}
	if len(detail.Messages) == 0 {
		t.Fatal("no messages stored")
	}
	body := detail.Messages[len(detail.Messages)-1].Body

	if strings.Contains(body, "fish:") || strings.Contains(body, "心情 70/100") ||
		strings.Contains(body, "Gemini 4") || strings.Contains(body, "kaggle") {
		t.Fatalf("发出去的消息里仍有 fish 内容：%q", body)
	}
	if !strings.Contains(body, "没有出站过滤") || !strings.Contains(body, "正文收尾") {
		t.Fatalf("正文被误删：%q", body)
	}
	t.Logf("outbound body = %q", body)

	// 单独一行心情（没有标记）也要剥掉——今天实际漏的就是这种。
	if _, err := ch.SendProactive(ctx, "bob", "结论不变。\n心情 70/100，\"主人难过\"", "task:fish-outbound-2"); err != nil {
		t.Fatalf("send proactive 2: %v", err)
	}
	detail, err = bobClient.Conversation(ctx, convs[0].ID, true)
	if err != nil {
		t.Fatalf("conversation detail 2: %v", err)
	}
	body = detail.Messages[len(detail.Messages)-1].Body
	if strings.Contains(body, "心情 70/100") || strings.Contains(body, "主人难过") {
		t.Fatalf("心情行没剥掉：%q", body)
	}
}
