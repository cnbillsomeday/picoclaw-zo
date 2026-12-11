package fish

import (
	"strings"
	"testing"
)

// 今天（2026-12-11）报告里实际漏出去的那一行：没有标记，只有心情行。
const leakedMoodLine = `心情 70/100，"主人为 16 个 kaggle 账号一夜全封而难过"`

func TestSanitizeOutboundRemovesLeakedMoodLine(t *testing.T) {
	in := "我们这边也有自动注入，但没有出站过滤。\n" + leakedMoodLine + "\n靠的是 agent 自觉。"
	out, n := SanitizeOutbound(in)
	if n == 0 {
		t.Fatalf("应该剥掉心情行，原文未动：%q", out)
	}
	if strings.Contains(out, "心情 70/100") || strings.Contains(out, "kaggle") {
		t.Fatalf("心情行没剥干净：%q", out)
	}
	if !strings.Contains(out, "自动注入") || !strings.Contains(out, "agent 自觉") {
		t.Fatalf("正文被误删：%q", out)
	}
}

func TestSanitizeOutboundRemovesWholeBlock(t *testing.T) {
	in := "正文第一句。\n<!--fish:start-->\n## 心情（现算，会自然回落）\n心情 72/100（基线 70），开心+3\n" +
		"## 记忆（自动召回，按相关的旧事；不确定就说不记得，别顺着编）\n- [2026-12-02] 默认模型换成 Gemini 4\n<!--fish:end-->\n正文最后一句。"
	out, n := SanitizeOutbound(in)
	if strings.Contains(out, "fish:") || strings.Contains(out, "Gemini 4") || strings.Contains(out, "心情") {
		t.Fatalf("整块没剥干净：%q", out)
	}
	if out != "正文第一句。\n\n正文最后一句。" {
		t.Fatalf("正文之间应只剩一个空行，得到 %q", out)
	}
	if n != 1 {
		t.Fatalf("整块算一次剥离，得到 %d", n)
	}
}

func TestSanitizeOutboundUnclosedBlockStripsToEnd(t *testing.T) {
	in := "先说结论。\n<!--fish:start-->\n## 心情（现算，会自然回落）\n心情 70/100"
	out, _ := SanitizeOutbound(in)
	if out != "先说结论。" {
		t.Fatalf("没闭合的块要剥到结尾，得到 %q", out)
	}
}

func TestSanitizeOutboundScatteredParts(t *testing.T) {
	in := "> ## 心情（现算，会自然回落）\n> 心情 70/100（基线 70）\n- [无日期] 平台：`sign_mode=strict`\n- [2026-12-02] 默认模型换成 Gemini 4\n真正的回复在这里。"
	out, n := SanitizeOutbound(in)
	if strings.Contains(out, "心情") || strings.Contains(out, "Gemini") || strings.Contains(out, "sign_mode") {
		t.Fatalf("散落的心情行/标题/召回条目没剥干净：%q", out)
	}
	if out != "真正的回复在这里。" {
		t.Fatalf("正文被误删：%q", out)
	}
	if n != 4 {
		t.Fatalf("应剥掉 4 行，得到 %d", n)
	}
}

func TestSanitizeOutboundSpeakMarker(t *testing.T) {
	out, n := SanitizeOutbound("<!--speak-up-->今天想跟你说一句。")
	if out != "今天想跟你说一句。" || n != 1 {
		t.Fatalf("speak 标记没剥掉：%q / %d", out, n)
	}
}

func TestSanitizeOutboundKeepsOrdinaryText(t *testing.T) {
	cases := []string{
		"今天心情不错，去钓鱼了。",
		"心情 / 100 这种写法很奇怪。",
		"## 心情\n今天还行。",
		"- [2026-12-02] 开会记录\n- [2026-12-03] 回访",
		"",
	}
	for _, in := range cases {
		out, n := SanitizeOutbound(in)
		if n != 0 || out != in {
			t.Fatalf("普通文字不该被动：%q → %q（剥了 %d）", in, out, n)
		}
	}
}

func TestSanitizeOutboundAllFishBecomesEmpty(t *testing.T) {
	out, n := SanitizeOutbound("<!--fish:start-->\n心情 70/100\n<!--fish:end-->")
	if out != "" || n == 0 {
		t.Fatalf("整条都是面板时应剥成空串，得到 %q / %d", out, n)
	}
}
