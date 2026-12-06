package ui

import (
	"fmt"
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/display"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/layout"
	"github.com/lobehub/lobe-mygo/pkg/lucide"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

func (a *AppView) flyout(c *ui.Context, snap model.Snapshot) {
	tk := theme.TokensOf(c)
	online, warn, tunnelErr := 0, 0, 0
	for _, inst := range snap.Instances {
		switch inst.Health() {
		case model.HealthHealthy:
			online++
		case model.HealthUpstreamWarn:
			warn++
		case model.HealthTunnelError:
			tunnelErr++
		}
	}
	summary := fmt.Sprintf("共 %d 个实例 · 在线 %d · 上游异常 %d", len(snap.Instances), online, warn)
	if tunnelErr > 0 {
		summary += fmt.Sprintf(" · 隧道异常 %d", tunnelErr)
	}

	ui.Column(c).Fill().Padding(14).Gap(11).Background(tk.BgLayout).Children(func() {
		ui.Row(c).Gap(9).AlignItems(ui.Center).FillWidth().Children(func() {
			ui.Row(c).Size(28, 28).Radius(8).Shrink(0).Center().Background(tk.PrimaryBg).Children(func() {
				ui.Icon(c, lucide.Boxes()).FontSize(17).TextColor(tk.Primary)
			})
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, "inferlink Desktop").FontSize(14).FontWeight(700).TextColor(tk.Text).SingleLine()
				ui.Text(c, summary).FontSize(11).TextColor(tk.TextTertiary).SingleLine()
			})
			if len(snap.Instances) == 0 {
				display.Tag(c, "未配对", display.TagProps{Color: display.TagColor(""), Size: theme.Small})
			} else {
				healthTag(c, snap.OverallHealth())
			}
		})

		if alertTitle, alertDesc, alertType := flyoutAlert(snap); alertTitle != "" {
			feedback.Alert(c, alertTitle, feedback.AlertProps{
				Type:        alertType,
				Description: alertDesc,
				Selectable:  true,
			})
		}

		if len(snap.Instances) == 0 {
			ui.Column(c).Grow(1).Basis(0).Center().Children(func() {
				display.Empty(c, display.EmptyProps{
					Icon:        lucide.Unplug(),
					Title:       "还没有隧道实例",
					Description: "新增隧道后即可在托盘弹层快速启停。",
					Action: func() {
						if action.Button(c, "新增隧道", action.ButtonProps{Variant: action.Primary}).Clicked() {
							a.openConnectDrawerLocked()
							a.openMainWindow(c, "")
						}
					},
				})
			})
		} else {
			layout.ScrollArea(c, layout.ScrollAreaProps{Direction: layout.Vertical, Fade: true}, func() {
				ui.Column(c).Gap(8).FillWidth().Children(func() {
					for _, inst := range snap.Instances {
						a.flyoutInstance(c, snap, inst)
					}
				})
			}).Grow(1).Basis(0).MinHeight(0).MinWidth(0)
		}

		ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary)
		ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().FillWidth().Children(func() {
			if b := action.Button(c, "打开主窗口", action.ButtonProps{Variant: action.Primary, Size: theme.Small}); b.Clicked() {
				a.openMainWindow(c, a.selected)
			}
			if b := action.Button(c, "新增隧道", action.ButtonProps{Size: theme.Small}); b.Clicked() {
				a.openConnectDrawerLocked()
				a.openMainWindow(c, a.selected)
			}
			if b := action.Button(c, "退出桌面端", action.ButtonProps{Size: theme.Small}); b.Clicked() {
				a.quitDesktop(c)
			}
		})
	})
}

func flyoutAlert(snap model.Snapshot) (string, string, feedback.AlertType) {
	var lines []string
	hasTunnel := false
	for _, inst := range snap.Instances {
		switch inst.Health() {
		case model.HealthUpstreamWarn:
			detail := probeDetail(inst)
			if detail == "" {
				detail = "上游推理服务未就绪"
			}
			lines = append(lines, inst.DisplayName()+"："+detail)
		case model.HealthTunnelError:
			hasTunnel = true
			detail := inst.LastError
			if detail == "" {
				detail = fmt.Sprintf("隧道会话 %s，未建立可用连接", sessionText(inst))
			}
			lines = append(lines, inst.DisplayName()+"："+detail)
		}
	}
	if len(lines) == 0 {
		return "", "", feedback.Warning
	}
	count := len(lines)
	if count > 3 {
		lines = append(lines[:3], fmt.Sprintf("另有 %d 个异常实例…", count-3))
	}
	kind := feedback.Warning
	if hasTunnel {
		kind = feedback.Error
	}
	title := fmt.Sprintf("%d 个实例需要处理", count)
	return title, strings.Join(lines, "；"), kind
}

func (a *AppView) flyoutInstance(c *ui.Context, snap model.Snapshot, inst model.InstanceStatus) {
	tk := theme.TokensOf(c)
	b := layout.Block(c, layout.BlockProps{Variant: layout.BlockOutlined})
	b.Padding(10).FillWidth().Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Start).FillWidth().Children(func() {
			ui.Box(c).Size(8, 8).Radius(4).Margin(3, 0, 0, 0).Shrink(0).Background(healthColor(tk, inst.Health()))
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, inst.DisplayName()).FontSize(12.5).FontWeight(600).TextColor(tk.Text).SingleLine()
				ui.Text(c, flyoutMeta(inst)).FontSize(10.5).TextColor(tk.TextTertiary).SingleLine()
			})
			healthTag(c, inst.Health())
		})

		ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Margin(6, 0, 0, 0).Children(func() {
			tunnelBusy := a.busy[a.stateKey("tunnel", inst.ConnectID)]
			if tunnelBusy {
				feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
			}
			if inst.Running {
				restart := action.Button(c, "重启", action.ButtonProps{Size: theme.Small})
				restart.Disabled(tunnelBusy)
				if restart.Clicked() {
					a.tunnelActionFor(c, inst.ConnectID, "隧道已重启", func() error {
						return a.ctrl.RestartTunnel(inst.ConnectID, false)
					})
				}
				stop := action.Button(c, "停止", action.ButtonProps{Size: theme.Small})
				stop.Disabled(tunnelBusy).TextColor(tk.Error)
				if stop.Clicked() {
					a.tunnelActionFor(c, inst.ConnectID, "隧道已停止", func() error {
						return a.ctrl.StopTunnel(inst.ConnectID, false)
					})
				}
			} else {
				start := action.Button(c, "启动", action.ButtonProps{Variant: action.Primary, Size: theme.Small})
				start.Disabled(tunnelBusy)
				if start.Clicked() {
					a.tunnelActionFor(c, inst.ConnectID, "隧道已启动", func() error {
						return a.ctrl.StartTunnel(inst.ConnectID, false)
					})
				}
			}

			if svc, bound := snap.UpstreamServices[inst.ConnectID]; bound && svc.Bound {
				upBusy := a.busy[a.stateKey("upstream", inst.ConnectID)]
				if svc.Running {
					stop := action.Button(c, "停止上游", action.ButtonProps{Size: theme.Small})
					stop.Disabled(upBusy)
					if stop.Clicked() {
						a.upstreamAction(c, inst.ConnectID, "已停止上游服务", func() error {
							return a.ctrl.StopUpstreamService(inst.ConnectID)
						})
					}
				} else {
					start := action.Button(c, "拉起上游", action.ButtonProps{Size: theme.Small})
					start.Disabled(upBusy)
					if start.Clicked() {
						a.upstreamAction(c, inst.ConnectID, "已启动上游服务", func() error {
							return a.ctrl.StartUpstreamService(inst.ConnectID)
						})
					}
				}
			}

			if btn := action.Button(c, "详情", action.ButtonProps{Variant: action.Text, Size: theme.Small}); btn.Clicked() {
				a.setSelectionLocked(inst.ConnectID)
				a.openMainWindow(c, inst.ConnectID)
			}
		})
	})
}

func flyoutMeta(inst model.InstanceStatus) string {
	parts := []string{tunnelStateText(inst)}
	if inst.CertExpiresAt != nil {
		parts = append(parts, fmt.Sprintf("证书剩 %d 天", inst.CertDaysLeft))
	}
	state := ""
	if inst.UpstreamProbe != nil {
		state = inst.UpstreamProbe.State
	}
	parts = append(parts, "上游"+probeStateText(state))
	return strings.Join(parts, " · ")
}
