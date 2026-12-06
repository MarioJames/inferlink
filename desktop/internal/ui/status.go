package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/display"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

func healthLabel(h model.HealthLevel) string {
	switch h {
	case model.HealthHealthy:
		return "完全可用"
	case model.HealthUpstreamWarn:
		return "上游异常"
	case model.HealthTunnelError:
		return "隧道异常"
	default:
		return "已停止"
	}
}

func healthTagColor(h model.HealthLevel) display.TagColor {
	switch h {
	case model.HealthHealthy:
		return display.TagSuccess
	case model.HealthUpstreamWarn:
		return display.TagWarning
	case model.HealthTunnelError:
		return display.TagError
	default:
		return display.TagColor("")
	}
}

func healthColor(tk *theme.Tokens, h model.HealthLevel) ui.Color {
	switch h {
	case model.HealthHealthy:
		return tk.Success
	case model.HealthUpstreamWarn:
		return tk.Warning
	case model.HealthTunnelError:
		return tk.Error
	default:
		return tk.TextQuaternary
	}
}

func statusDot(c *ui.Context, h model.HealthLevel) {
	tk := theme.TokensOf(c)
	ui.Box(c).Size(8, 8).Radius(4).Shrink(0).Background(healthColor(tk, h))
}

func healthTag(c *ui.Context, h model.HealthLevel) {
	display.Tag(c, healthLabel(h), display.TagProps{Color: healthTagColor(h), Size: theme.Small})
}

func sessionText(inst model.InstanceStatus) string {
	return fmt.Sprintf("%d/%d", inst.SessionsReady, inst.SessionsTarget)
}

func tunnelStateText(inst model.InstanceStatus) string {
	if !inst.Running {
		return "已停止"
	}
	return "在线 " + sessionText(inst)
}

func runModeText(inst model.InstanceStatus) string {
	mode := inst.Mode
	if mode == "" {
		mode = "daemon"
	}
	if inst.SystemdUnit != "" {
		mode = "systemd --user · " + inst.SystemdUnit
	}
	if inst.PID > 0 {
		return fmt.Sprintf("%s · PID %d", mode, inst.PID)
	}
	return mode
}

func certText(inst model.InstanceStatus) string {
	if inst.CertExpiresAt == nil {
		if inst.CertDaysLeft > 0 {
			return fmt.Sprintf("剩余 %d 天（到期时间未提供）", inst.CertDaysLeft)
		}
		return "证书信息暂不可用"
	}
	expiry := inst.CertExpiresAt.Local().Format("2006-01-02 15:04")
	return fmt.Sprintf("%s（剩 %d 天）", expiry, inst.CertDaysLeft)
}

func certExpiringSoon(inst model.InstanceStatus) bool {
	return inst.CertExpiresAt != nil && inst.CertDaysLeft < 10
}

func probeStateText(state string) string {
	switch state {
	case "ready":
		return "就绪"
	case "starting":
		return "加载中"
	case "unreachable":
		return "未启动"
	case "auth_required":
		return "需鉴权"
	case "":
		return "未探测"
	default:
		return state
	}
}

func probeTagColor(state string) display.TagColor {
	switch state {
	case "ready":
		return display.TagSuccess
	case "auth_required":
		return display.TagInfo
	case "starting":
		return display.TagProcessing
	case "unreachable":
		return display.TagError
	default:
		return display.TagColor("")
	}
}

func probeStateTag(c *ui.Context, state string) {
	display.Tag(c, probeStateText(state), display.TagProps{Color: probeTagColor(state), Size: theme.Small})
}

func probeDetail(inst model.InstanceStatus) string {
	if inst.UpstreamProbe != nil && inst.UpstreamProbe.Detail != "" {
		return inst.UpstreamProbe.Detail
	}
	if inst.UpstreamDetail != "" {
		return inst.UpstreamDetail
	}
	if inst.LastError != "" {
		return inst.LastError
	}
	return ""
}

func probeEngine(inst model.InstanceStatus) string {
	if inst.UpstreamProbe != nil && inst.UpstreamProbe.Engine != "" {
		return inst.UpstreamProbe.Engine
	}
	return "未识别"
}

func probeModels(inst model.InstanceStatus) []string {
	if inst.UpstreamProbe != nil {
		return inst.UpstreamProbe.Models
	}
	return nil
}

func probeLatency(inst model.InstanceStatus) string {
	if inst.UpstreamProbe != nil && inst.UpstreamProbe.LatencyMs > 0 {
		return fmt.Sprintf("%d ms", inst.UpstreamProbe.LatencyMs)
	}
	return "—"
}

func probeCheckedAt(inst model.InstanceStatus) string {
	if inst.UpstreamProbe == nil || inst.UpstreamProbe.CheckedAt == "" {
		return "尚未探测"
	}
	t, err := time.Parse(time.RFC3339, inst.UpstreamProbe.CheckedAt)
	if err != nil {
		return inst.UpstreamProbe.CheckedAt
	}
	return t.Local().Format("15:04:05")
}

func bindingModeText(mode model.UpstreamBindingMode) string {
	switch mode {
	case model.UpstreamModeSystemdUser:
		return "systemd --user"
	case model.UpstreamModeCommand, "":
		return "自定义命令"
	default:
		return string(mode)
	}
}

func bindingName(b *model.UpstreamBinding) string {
	if b == nil {
		return "未命名"
	}
	if b.Label != "" {
		return b.Label
	}
	if b.Mode == model.UpstreamModeSystemdUser && b.Unit != "" {
		return b.Unit
	}
	if b.Command != "" {
		return b.Command
	}
	return "未命名"
}

func shortCommand(command string, limit int) string {
	command = strings.TrimSpace(command)
	if limit > 0 && len([]rune(command)) > limit {
		runes := []rune(command)
		return string(runes[:limit]) + "…"
	}
	return command
}

func checkStatusLabel(status string) (string, display.TagColor) {
	switch strings.ToLower(status) {
	case "ok":
		return "OK", display.TagSuccess
	case "warn":
		return "WARN", display.TagWarning
	case "fail":
		return "FAIL", display.TagError
	default:
		return strings.ToUpper(status), display.TagColor("")
	}
}
