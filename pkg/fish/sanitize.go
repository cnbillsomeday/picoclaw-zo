package fish

import (
	"regexp"
	"strings"
	"sync/atomic"
)

// 出站清洗：fish 把「心情 + 召回记忆」注入到模型的上下文里，那是 agent 的
// 内部状态，不是对话内容。模型会把它当成"刚才看到的话"抄进回复，所以凡是
// 要发出去的文字，都先在这里剥一遍。
//
// 规则只认 fish 自己的格式，普通聊天里提到"心情"两个字不会被误删：
//   - 整块 <!--fish:start-->…<!--fish:end-->（没闭合的，从起点剥到结尾）
//   - 主动搭话的 <!--speak-up--> 标记
//   - 心情行：「心情 72/100 …」
//   - 两个标题行：「## 心情（现算…」「## 记忆（自动召回…」
//   - 召回条目「- [2026-12-02] …」——只在同一段文字里出现了 fish 特征时才剥，
//     避免误删正常的带日期列表。

var (
	fishBlockRe = regexp.MustCompile(`(?s)<!--fish:start-->.*?(?:<!--fish:end-->|$)`)

	// 行首允许引用符号（>、＞）和 markdown 强调，模型抄的时候常带一层。
	fishLinePrefix = `^[ \t＞>]*[#*_ \t]*`
	fishMoodLineRe = regexp.MustCompile(fishLinePrefix + `心情[ \t]*\d{1,3}[ \t]*/[ \t]*100\b`)

	fishMoodHeadingRe = regexp.MustCompile(fishLinePrefix + `心情（现算`)
	fishMemHeadingRe  = regexp.MustCompile(fishLinePrefix + `记忆（自动召回`)
	fishRecallItemRe  = regexp.MustCompile(`^[ \t＞>]*[-*+][ \t]*\[(?:\d{4}-\d{2}-\d{2}|无日期)\]`)

	// 任意一处命中就说明这段文字里有 fish 的东西。
	fishAnyRe = regexp.MustCompile(`(?m)` + fishMoodLineRe.String() + `|<!--fish:start-->|<!--speak-up-->|` +
		fishMoodHeadingRe.String() + `|` + fishMemHeadingRe.String())
)

// stripLogger 在真的剥掉东西时被调用一次（removed = 片段数，before/after = 字数）。
// fish 是纯逻辑包，不直接打日志；由装它的进程在启动时注入一个记录函数。
var stripLogger atomic.Pointer[func(removed, before, after int)]

// SetStripLogger 设置剥离回调（传 nil 关闭）。
func SetStripLogger(fn func(removed, before, after int)) {
	if fn == nil {
		stripLogger.Store(nil)
		return
	}
	stripLogger.Store(&fn)
}

// SanitizeOutbound 剥掉要发出去的文字里的 fish 注入内容。
// 第二个返回值是剥掉的片段数（0 表示原文未动）。
func SanitizeOutbound(s string) (string, int) {
	if s == "" || !fishAnyRe.MatchString(s) {
		// 快速通道：没有任何 fish 特征就不分配内存（出站路径会被频繁调用）。
		return s, 0
	}

	removed := 0
	out := fishBlockRe.ReplaceAllStringFunc(s, func(block string) string {
		removed++
		return "\n"
	})
	if n := strings.Count(out, "<!--speak-up-->"); n > 0 {
		out = strings.ReplaceAll(out, "<!--speak-up-->", "")
		removed += n
	}

	lines := strings.Split(out, "\n")
	keep := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fishMoodLineRe.MatchString(trimmed) || fishMoodHeadingRe.MatchString(trimmed) ||
			fishMemHeadingRe.MatchString(trimmed) {
			removed++
			continue
		}
		keep = append(keep, line)
	}

	// 同一段里确认有 fish 内容，才把散落的召回条目一并剥掉。
	filtered := keep[:0]
	for _, line := range keep {
		if fishRecallItemRe.MatchString(strings.TrimSpace(line)) {
			removed++
			continue
		}
		filtered = append(filtered, line)
	}

	out = strings.Join(filtered, "\n")
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	out = strings.TrimSpace(out)
	if removed > 0 {
		if fn := stripLogger.Load(); fn != nil {
			(*fn)(removed, len(s), len(out))
		}
	}
	return out, removed
}
