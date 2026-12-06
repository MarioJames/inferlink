package ui

import (
	"fmt"
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/choice"
	"github.com/lobehub/lobe-mygo/pkg/display"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/layout"
	"github.com/lobehub/lobe-mygo/pkg/lucide"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

func (a *AppView) overview(c *ui.Context, snap model.Snapshot, inst model.InstanceStatus, pad float32) {
	layout.ScrollArea(c, layout.ScrollAreaProps{Direction: layout.Vertical, Fade: true}, func() {
		ui.Column(c).Padding(14, pad, 20, pad).Gap(12).Children(func() {
			gap := float32(12)
			if pad < 20 {
				gap = 10
			}
			ui.Row(c).Gap(gap).AlignItems(ui.Start).FillWidth().Children(func() {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
					a.tunnelCard(c, inst)
				})
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
					a.upstreamCard(c, inst)
				})
			})
			a.hostingBlock(c, snap, inst)
		})
	}).Grow(1).Basis(0).MinHeight(0).MinWidth(0)
}

func (a *AppView) tunnelCard(c *ui.Context, inst model.InstanceStatus) {
	tk := theme.TokensOf(c)
	b := cardBlock(c)
	b.Padding(14).FillWidth().Children(func() {
		cardTitle(c, lucide.Link(), "隧道与证书")
		ui.Column(c).Gap(8).Margin(10, 0, 0, 0).Children(func() {
			kvRow(c, "隧道状态", 86, func() {
				ui.Row(c).Gap(7).AlignItems(ui.Center).Wrap().Children(func() {
					color := display.TagSuccess
					if !inst.Running {
						color = display.TagColor("")
					} else if inst.Health() == model.HealthTunnelError {
						color = display.TagError
					}
					display.Tag(c, tunnelStateText(inst), display.TagProps{Color: color, Size: theme.Small})
				})
			})
			kvText(c, "运行模式", 86, runModeText(inst))
			kvText(c, "中继地址", 86, valueOr(inst.Server, "未配置"))
			kvCert(c, inst)

			ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary).Margin(5, 0, 3, 0)

			ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, "开机自动启动隧道（systemd --user）").FontSize(12).TextColor(tk.Text)
					ui.Text(c, "调用 inferlink install / uninstall --json").FontSize(11).TextColor(tk.TextTertiary)
				})
				a.autostartSwitch(c, inst)
			})
		})
	})
}

func (a *AppView) autostartSwitch(c *ui.Context, inst model.InstanceStatus) {
	key := a.stateKey("autostart", inst.ConnectID)
	busy := a.busy[key]
	on := a.autostart[inst.ConnectID]
	if busy {
		feedbackSpin(c)
	}
	sw := choice.Switch(c, &on, choice.SwitchProps{Size: theme.Small})
	sw.Disabled(busy)
	if on == a.autostart[inst.ConnectID] {
		return
	}
	a.autostart[inst.ConnectID] = on
	previous := !on
	a.startAction(c, key, func() error {
		return a.ctrl.SetAutostart(inst.ConnectID, on)
	}, func(err error) {
		if err != nil {
			a.autostart[inst.ConnectID] = previous
			a.setToastLocked("error", "保存开机自启失败："+err.Error())
			return
		}
		a.setToastLocked("success", "开机自启设置已保存")
	})
}

func feedbackSpin(c *ui.Context) {
	sp := feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
	sp.Shrink(0)
}

func (a *AppView) upstreamCard(c *ui.Context, inst model.InstanceStatus) {
	tk := theme.TokensOf(c)
	state := ""
	if inst.UpstreamProbe != nil {
		state = inst.UpstreamProbe.State
	}
	b := cardBlock(c)
	b.Padding(14).FillWidth().Children(func() {
		cardTitle(c, lucide.Cpu(), "底层推理服务")
		ui.Column(c).Gap(8).Margin(10, 0, 0, 0).Children(func() {
			kvText(c, "上游地址", 86, valueOr(inst.Upstream, "未配置"))
			kvRow(c, "探活状态", 86, func() {
				ui.Row(c).AlignSelf(ui.Start).Children(func() {
					probeStateTag(c, state)
				})
			})
			kvRow(c, "识别引擎", 86, func() {
				ui.Text(c, probeEngine(inst)).FontSize(12).Font("monospace").TextColor(tk.Text)
			})
			kvRow(c, "已加载模型", 86, func() {
				models := probeModels(inst)
				if len(models) == 0 {
					ui.Text(c, "未探测到模型").FontSize(12).TextColor(tk.TextTertiary)
					return
				}
				ui.Row(c).Gap(5).Wrap().Children(func() {
					for _, m := range models {
						display.Tag(c, m, display.TagProps{Color: display.TagGeekblue, Size: theme.Small})
					}
				})
			})
			kvText(c, "探活延迟", 86, probeLatency(inst))
			kvText(c, "最近探测", 86, probeCheckedAt(inst))

			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				key := a.stateKey("probe", inst.ConnectID)
				if a.busy[key] {
					feedbackSpin(c)
				}
				label := "立即探测"
				if a.busy[key] {
					label = "探测中…"
				}
				b := action.Button(c, label, action.ButtonProps{Size: theme.Small})
				b.Disabled(a.busy[key])
				if b.Clicked() {
					a.startAction(c, key, func() error {
						a.ctrl.Refresh(true)
						return nil
					}, func(err error) {
						if err != nil {
							a.setToastLocked("error", "重新探测失败："+err.Error())
							return
						}
						a.setToastLocked("info", "已请求重新探测上游服务")
					})
				}
			})
		})
	})
}

func (a *AppView) hostingBlock(c *ui.Context, snap model.Snapshot, inst model.InstanceStatus) {
	tk := theme.TokensOf(c)
	svc, bound := snap.UpstreamServices[inst.ConnectID]
	bound = bound && svc.Bound

	b := cardBlock(c)
	b.Padding(14).FillWidth().Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).FillWidth().Children(func() {
			cardTitle(c, lucide.Terminal(), "本地推理服务托管")
			ui.Box(c).Grow(1)
			if bound {
				display.Tag(c, "已绑定", display.TagProps{Color: display.TagSuccess, Size: theme.Small})
			} else {
				display.Tag(c, "未绑定", display.TagProps{Color: display.TagColor(""), Size: theme.Small})
			}
		})

		if !bound {
			ui.Column(c).Gap(10).Margin(12, 0, 0, 0).Children(func() {
				ui.Text(c, "绑定本地启动命令后，桌面端可以直接拉起/停止 vLLM、Ollama 等本地推理服务，并在上游异常时给出明确状态。").
					FontSize(12).TextColor(tk.TextSecondary)
				if b := action.Button(c, "绑定本地启动命令", action.ButtonProps{}); b.Clicked() {
					a.openBindingDrawerLocked(inst.ConnectID, nil)
				}
			})
			return
		}

		binding := svc.Binding
		key := a.stateKey("upstream", inst.ConnectID)
		busy := a.busy[key]
		ui.Column(c).Gap(8).Margin(10, 0, 0, 0).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, bindingName(binding)).FontSize(13).FontWeight(600).TextColor(tk.Text).SingleLine()
				display.Tag(c, bindingModeText(bindingMode(binding)), display.TagProps{Color: display.TagGeekblue, Size: theme.Small})
				if svc.Running {
					display.Tag(c, fmt.Sprintf("运行中 · PID %d", svc.PID), display.TagProps{Color: display.TagSuccess, Size: theme.Small})
				} else {
					display.Tag(c, "未运行", display.TagProps{Color: display.TagColor(""), Size: theme.Small})
				}
			})
			if binding != nil {
				detail := strings.TrimSpace(binding.Command)
				if binding.Mode == model.UpstreamModeSystemdUser {
					detail = "systemctl --user start " + binding.Unit
				}
				if binding.WorkDir != "" {
					detail += "  ·  工作目录 " + binding.WorkDir
				}
				if detail != "" {
					ui.Text(c, shortCommand(detail, 160)).FontSize(11).Font("monospace").TextColor(tk.TextSecondary).SingleLine()
				}
			}

			if svc.LastError != "" {
				feedback.Alert(c, "本地推理服务上次启动失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: svc.LastError,
					Selectable:  true,
				})
			}
			if svc.LastExit != "" {
				ui.Text(c, "上次退出："+svc.LastExit).FontSize(11).TextColor(tk.Warning)
			}

			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				if busy {
					feedbackSpin(c)
				}
				start := action.Button(c, "启动上游服务", action.ButtonProps{Variant: action.Primary, Size: theme.Small})
				start.Disabled(busy)
				if start.Clicked() {
					a.upstreamAction(c, inst.ConnectID, "已启动上游服务", func() error {
						return a.ctrl.StartUpstreamService(inst.ConnectID)
					})
				}
				stop := action.Button(c, "停止上游服务", action.ButtonProps{Size: theme.Small})
				stop.Disabled(busy)
				if stop.Clicked() {
					a.upstreamAction(c, inst.ConnectID, "已停止上游服务", func() error {
						return a.ctrl.StopUpstreamService(inst.ConnectID)
					})
				}
				restart := action.Button(c, "重启上游服务", action.ButtonProps{Size: theme.Small})
				restart.Disabled(busy)
				if restart.Clicked() {
					a.upstreamAction(c, inst.ConnectID, "已重启上游服务", func() error {
						return a.ctrl.RestartUpstreamService(inst.ConnectID)
					})
				}
				edit := action.Button(c, "编辑绑定", action.ButtonProps{Size: theme.Small})
				edit.Disabled(busy)
				if edit.Clicked() {
					a.openBindingDrawerLocked(inst.ConnectID, svc.Binding)
				}
			})

			if len(svc.RecentLogs) > 0 {
				ui.Column(c).Gap(5).Children(func() {
					ui.Text(c, "最近输出").FontSize(11).FontWeight(600).TextColor(tk.TextSecondary)
					ui.Column(c).Padding(9).Radius(tk.BorderRadiusSM).FillWidth().
						Background(tk.FillQuaternary).Clip().Children(func() {
						for _, line := range tail(svc.RecentLogs, 8) {
							ui.Text(c, line).Font("monospace").FontSize(11).TextColor(tk.TextSecondary)
						}
					})
				})
			} else {
				ui.Text(c, "尚无 stdout / stderr 输出").FontSize(11).TextColor(tk.TextTertiary)
			}
		})
	})
}

func (a *AppView) upstreamAction(c *ui.Context, connectID, success string, work func() error) {
	key := a.stateKey("upstream", connectID)
	a.startAction(c, key, work, func(err error) {
		if err != nil {
			a.setToastLocked("error", err.Error())
			return
		}
		a.setToastLocked("success", success)
	})
}

func (a *AppView) detailFooter(c *ui.Context, inst model.InstanceStatus, pad float32) {
	tk := theme.TokensOf(c)
	_, height := c.Size()
	compact := height < 660
	row := ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).
		Justify(ui.SpaceBetween).Background(tk.BgContainer).
		BorderWidth(1, 0, 0, 0).BorderColor(tk.BorderSecondary)
	if compact {
		row.Padding(6, pad, 7, pad)
	} else {
		row.Padding(8, pad, 10, pad)
	}
	row.Children(func() {
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, "解绑后将删除本机配对与证书。").FontSize(12).TextColor(tk.TextSecondary)
			if !compact {
				ui.Text(c, "远程中继解绑失败时可仅清理本地状态。").FontSize(11).TextColor(tk.TextTertiary)
			}
		})
		b := action.Button(c, "解绑并移除", action.ButtonProps{Variant: action.Text})
		b.TextColor(tk.Error)
		if b.Clicked() {
			a.openRemoveLocked(inst.ConnectID)
		}
	})
}

func kvRow(c *ui.Context, label string, width float32, value func()) {
	tk := theme.TokensOf(c)
	ui.Row(c).Gap(10).AlignItems(ui.Start).FillWidth().Children(func() {
		ui.Column(c).Width(width).Shrink(0).Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(tk.TextTertiary).SingleLine()
		})
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(value)
	})
}

func kvText(c *ui.Context, label string, width float32, value string) {
	tk := theme.TokensOf(c)
	kvRow(c, label, width, func() {
		ui.Text(c, value).FontSize(12).Font("monospace").TextColor(tk.Text).SingleLine()
	})
}

func kvCert(c *ui.Context, inst model.InstanceStatus) {
	tk := theme.TokensOf(c)
	kvRow(c, "证书到期", 86, func() {
		ui.Column(c).Gap(2).Children(func() {
			color := tk.Text
			if certExpiringSoon(inst) {
				color = tk.Warning
			}
			ui.Text(c, certText(inst)).FontSize(12).TextColor(color)
			ui.Text(c, "剩余 < 10 天自动续期").FontSize(10).TextColor(tk.TextTertiary)
		})
	})
}

func valueOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func tail(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return lines[len(lines)-n:]
}

func bindingMode(b *model.UpstreamBinding) model.UpstreamBindingMode {
	if b == nil {
		return model.UpstreamModeCommand
	}
	return b.Mode
}
