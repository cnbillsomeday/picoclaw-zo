package fish

import "github.com/afjcjsbx/picoclaw/pkg/redact"

// InstallOutboundGuard 把出站清洗挂到 redact.Content 这个出站总关口上
// （bus.PublishOutbound 和 agent 出站都经过它）。fish 的注入段是 agent 的内部
// 状态，不该出现在任何发出去的文字里；由 agent 包在初始化时调用一次。
func InstallOutboundGuard() {
	redact.SetContentSanitizer(func(s string) string {
		cleaned, _ := SanitizeOutbound(s)
		return cleaned
	})
}

// 只要链接了 fish 包（agent / cron / 通道都会用它），出站守卫就自动挂上，
// 不依赖某个进程恰好记得调用一次。
func init() {
	InstallOutboundGuard()
}
