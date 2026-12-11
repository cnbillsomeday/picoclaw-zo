package fish

import (
	"errors"
	"strings"
	"testing"
)

// TestTechnicalContentReason 卡片只收情感与私人小事；技术内容要能被识别出来，
// 否则它会被自动召回并与主记忆形成新旧两版。
func TestTechnicalContentReason(t *testing.T) {
	technical := []string{
		"基线版本 zo.204",
		"网关在 18790 端口监听",
		"magpie 的地址是 192.168.101.180",
		"配置在 /root/.picoclaw/config.json",
		"用 systemctl 重启 launcher",
		"docker 部署 magpie",
		"windows 路径 C:\\Users\\louizen",
		"上次升级后回滚了一次",
	}
	for _, text := range technical {
		if reason := TechnicalContentReason(text); reason == "" {
			t.Errorf("应判为技术内容但没有识别：%q", text)
		}
	}

	private := []string{
		"主人说我说话直接点更好",
		"答应过周末陪主人散步",
		"被主人夸了，很开心",
		"主人最近工作很累，多关心一点",
		"记得主人不喜欢吃香菜",
		"和主人聊到小时候的事，很暖",
	}
	for _, text := range private {
		if reason := TechnicalContentReason(text); reason != "" {
			t.Errorf("私人记录被误判为技术内容（%s）：%q", reason, text)
		}
	}
}

// TestAddCardRejectsTechnical 写入路径必须真的拦住，而不只是有个判定函数。
func TestAddCardRejectsTechnical(t *testing.T) {
	workspace := t.TempDir()

	_, _, err := AddCard(workspace, NewCard{Text: "基线版本 zo.204"})
	if err == nil {
		t.Fatal("技术内容应当被拒绝写入")
	}
	var target *ErrTechnicalCard
	if !errors.As(err, &target) {
		t.Fatalf("错误类型不对：%T %v", err, err)
	}
	if target.Reason == "" {
		t.Error("错误信息应带上命中的特征")
	}

	// 拒绝后不应落盘。
	cards, loadErr := LoadCards(workspace)
	if loadErr != nil {
		t.Fatalf("LoadCards: %v", loadErr)
	}
	if len(cards) != 0 {
		t.Fatalf("被拒绝的卡不应写入，实际有 %d 张", len(cards))
	}
}

// TestAddCardForceBypasses 确认 Force 能跳过拦截（确有私人内容带技术词时）。
func TestAddCardForceBypasses(t *testing.T) {
	workspace := t.TempDir()

	card, _, err := AddCard(workspace, NewCard{
		Text:  "主人说以后 copilot 的事都别管了",
		Force: true,
	})
	if err != nil {
		t.Fatalf("Force 应跳过拦截：%v", err)
	}
	if card.ID == "" {
		t.Error("应返回卡片 id")
	}
}

// TestAddCardAcceptsPrivate 私人记录正常写入。
func TestAddCardAcceptsPrivate(t *testing.T) {
	workspace := t.TempDir()

	if _, _, err := AddCard(workspace, NewCard{Text: "被主人夸了，很开心"}); err != nil {
		t.Fatalf("私人记录应能写入：%v", err)
	}
	cards, err := LoadCards(workspace)
	if err != nil {
		t.Fatalf("LoadCards: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("应当有 1 张卡，实际 %d", len(cards))
	}
	if !strings.Contains(cards[0].Text, "主人") {
		t.Errorf("卡片内容不对：%q", cards[0].Text)
	}
}
