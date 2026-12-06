package ui

import (
	"fmt"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/display"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/layout"
	"github.com/lobehub/lobe-mygo/pkg/lucide"
	"github.com/lobehub/lobe-mygo/pkg/nav"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

func (a *AppView) sidebar(c *ui.Context, snap model.Snapshot, compact bool) {
	tk := theme.TokensOf(c)
	width := float32(252)
	if compact {
		width = 216
	}

	ui.Column(c).Width(width).Shrink(0).FillHeight().Background(tk.BgContainer).
		BorderWidth(0, 1, 0, 0).BorderColor(tk.BorderSecondary).Children(func() {
		ui.Row(c).Padding(16, 14, 14, 14).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Row(c).Size(32, 32).Radius(9).Shrink(0).Center().Background(tk.PrimaryBg).Children(func() {
				ui.Icon(c, lucide.Boxes()).FontSize(19).TextColor(tk.Primary)
			})
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, "inferlink Desktop").FontSize(16).FontWeight(700).TextColor(tk.Text).SingleLine()
				ui.Text(c, "隧道与本地推理服务").FontSize(11).TextColor(tk.TextTertiary).SingleLine()
			})
		})

		ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary)

		ui.Scroll(c).Grow(1).Basis(0).MinHeight(0).Children(func() {
			ui.Column(c).Padding(8, 6, 8, 6).Gap(2).Children(func() {
				if len(snap.Instances) == 0 {
					ui.Column(c).Padding(12, 8).Children(func() {
						display.Text(c, "还没有已配对的隧道实例。", display.TextProps{Type: display.TextSecondary, FontSize: 12})
					})
					return
				}
				for _, inst := range snap.Instances {
					a.sidebarInstance(c, inst, inst.ConnectID == a.selected)
				}
			})
		})

		ui.Column(c).Padding(10).Gap(8).Children(func() {
			add := action.Button(c, "新增隧道连接", action.ButtonProps{Variant: action.Primary})
			add.FillWidth()
			if add.Clicked() {
				a.openConnectDrawerLocked()
			}
			settings := action.Button(c, "设置与版本", action.ButtonProps{})
			settings.FillWidth()
			if settings.Clicked() {
				a.settingsOpen = true
			}
		})
	})
}

func (a *AppView) sidebarInstance(c *ui.Context, inst model.InstanceStatus, active bool) {
	tk := theme.TokensOf(c)
	row := ui.ButtonBase(c).Label(inst.DisplayName()).Row().Gap(9).MinHeight(54).
		Padding(7, 9).Radius(tk.BorderRadius).AlignSelf(ui.Stretch).Cursor(ui.CursorPointer)
	switch {
	case active:
		row.Background(tk.FillSecondary)
	case row.Hovered():
		row.Background(tk.FillTertiary)
	}

	row.Children(func() {
		statusDot(c, inst.Health())
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, inst.DisplayName()).FontSize(13).FontWeight(500).TextColor(tk.Text).SingleLine()
			ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Text(c, healthLabel(inst.Health())).FontSize(11).TextColor(healthColor(tk, inst.Health())).SingleLine()
				ui.Text(c, "·").FontSize(11).TextColor(tk.TextQuaternary)
				ui.Text(c, sessionText(inst)).FontSize(11).Font("monospace").TextColor(tk.TextTertiary).SingleLine()
			})
		})
	})

	if row.Clicked() {
		a.setSelectionLocked(inst.ConnectID)
	}
}

func (a *AppView) mainColumn(c *ui.Context, snap model.Snapshot, compact bool) {
	if snap.CLICompatError != "" {
		ui.Column(c).Padding(16, 20, 0, 20).Children(func() {
			feedback.Alert(c, "CLI 兼容性检查失败", feedback.AlertProps{
				Type:        feedback.Error,
				Description: snap.CLICompatError,
				Selectable:  true,
			})
		})
	}

	if len(snap.Instances) == 0 {
		ui.Column(c).Fill().Center().Padding(24).Children(func() {
			ui.Column(c).Width(430).MaxWidthPercent(100).Children(func() {
				display.Empty(c, display.EmptyProps{
					Icon:        lucide.Unplug(),
					Title:       "还没有隧道实例",
					Description: "粘贴管理端给出的 inferlink connect 命令即可新增隧道。桌面端只通过 inferlink CLI 的 --json 契约操作，不会重复保存密钥。",
					Action: func() {
						if action.Button(c, "新增隧道连接", action.ButtonProps{Variant: action.Primary}).Clicked() {
							a.openConnectDrawerLocked()
						}
					},
				})
			})
		})
		return
	}

	inst, ok := a.selectedInstance(snap)
	if !ok {
		ui.Column(c).Fill().Center().Padding(24).Children(func() {
			display.Empty(c, display.EmptyProps{
				Icon:        lucide.Server(),
				Title:       "选择一个隧道实例",
				Description: "从左侧列表选择实例以查看隧道、证书与上游推理服务状态。",
			})
		})
		return
	}

	pad := float32(24)
	if compact {
		pad = 16
	}

	ui.Column(c).Fill().MinWidth(0).MinHeight(0).Children(func() {
		a.detailHeader(c, inst, pad, compact)
		a.healthBanner(c, inst, pad)
		a.detailTabs(c, snap, inst, pad)
		a.detailFooter(c, inst, pad)
	})
}

func (a *AppView) detailHeader(c *ui.Context, inst model.InstanceStatus, pad float32, compact bool) {
	tk := theme.TokensOf(c)
	titleSize := float32(23)
	if compact {
		titleSize = 20
	}
	busy := a.busy[a.stateKey("tunnel", inst.ConnectID)]

	ui.Column(c).Padding(18, pad, 12, pad).Gap(10).Children(func() {
		ui.Row(c).Gap(14).AlignItems(ui.Start).Children(func() {
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(5).Children(func() {
				ui.Row(c).Gap(9).AlignItems(ui.Center).Wrap().Children(func() {
					ui.Text(c, inst.DisplayName()).FontSize(titleSize).FontWeight(700).TextColor(tk.Text).SingleLine()
					healthTag(c, inst.Health())
				})
				ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "connectId").FontSize(11).TextColor(tk.TextQuaternary)
					ui.Text(c, inst.ConnectID).FontSize(12).Font("monospace").TextColor(tk.TextSecondary).SingleLine()
				})
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Shrink(0).Children(func() {
				if busy {
					feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
				}
				if action.Button(c, "复制域名", action.ButtonProps{Size: theme.Small}).Clicked() {
					a.copyLocked(c, inst.Domain, "域名已复制")
				}
				if inst.Running {
					restart := action.Button(c, "重启", action.ButtonProps{Size: theme.Small})
					restart.Disabled(busy)
					if restart.Clicked() {
						a.tunnelActionFor(c, inst.ConnectID, "隧道已重启", func() error { return a.ctrl.RestartTunnel(inst.ConnectID, false) })
					}
					stop := action.Button(c, "停止", action.ButtonProps{Size: theme.Small})
					stop.Disabled(busy).TextColor(tk.Error)
					if stop.Clicked() {
						a.tunnelActionFor(c, inst.ConnectID, "隧道已停止", func() error { return a.ctrl.StopTunnel(inst.ConnectID, false) })
					}
					return
				}
				start := action.Button(c, "启动", action.ButtonProps{Variant: action.Primary, Size: theme.Small})
				start.Disabled(busy)
				if start.Clicked() {
					a.tunnelActionFor(c, inst.ConnectID, "隧道已启动", func() error { return a.ctrl.StartTunnel(inst.ConnectID, false) })
				}
			})
		})

		domain := inst.Domain
		if domain == "" {
			domain = "未分配域名"
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, lucide.Link()).FontSize(13).TextColor(tk.TextTertiary).Shrink(0)
			ui.Text(c, domain).FontSize(12).Font("monospace").TextColor(tk.TextSecondary).SingleLine().
				Grow(1).Basis(0).MinWidth(0)
		})
	})
}

func (a *AppView) tunnelActionFor(c *ui.Context, connectID, success string, work func() error) {
	key := a.stateKey("tunnel", connectID)
	a.startAction(c, key, work, func(err error) {
		if err != nil {
			a.setToastLocked("error", err.Error())
			return
		}
		a.setToastLocked("success", success)
	})
}

func (a *AppView) healthBanner(c *ui.Context, inst model.InstanceStatus, pad float32) {
	health := inst.Health()
	if health != model.HealthUpstreamWarn && health != model.HealthTunnelError {
		return
	}

	if health == model.HealthTunnelError {
		title := fmt.Sprintf("隧道连接异常（会话 %s）", sessionText(inst))
		detail := inst.LastError
		if detail == "" {
			detail = "隧道没有建立可用会话，远程端暂时无法访问。"
		}
		ui.Column(c).Padding(0, pad).Children(func() {
			feedback.Alert(c, title, feedback.AlertProps{
				Type:        feedback.Error,
				Description: detail + "。可尝试重启或停止隧道后检查日志。",
				Selectable:  true,
			})
		})
		return
	}

	detail := probeDetail(inst)
	title := "本地推理服务未就绪"
	if inst.UpstreamProbe != nil && inst.UpstreamProbe.State == "starting" {
		title = "本地推理服务正在加载"
	}
	if detail == "" {
		detail = "上游推理服务当前不可用。"
	}
	ui.Column(c).Padding(0, pad).Children(func() {
		feedback.Alert(c, title, feedback.AlertProps{
			Type:        feedback.Warning,
			Description: detail + "。隧道连接正常；启动或恢复上游服务后，远程地址会自动恢复可用。",
			Selectable:  true,
		})
	})
}

func (a *AppView) detailTabs(c *ui.Context, snap model.Snapshot, inst model.InstanceStatus, pad float32) {
	tk := theme.TokensOf(c)
	before := a.tab

	ui.Column(c).Grow(1).Basis(0).MinHeight(0).MinWidth(0).Children(func() {
		ui.Row(c).Padding(12, pad, 10, pad).AlignItems(ui.Center).FillWidth().
			BorderWidth(0, 0, 1, 0).BorderColor(tk.BorderSecondary).Children(func() {
			ui.Row(c).Radius(tk.BorderRadiusLG).Border(1, tk.BorderSecondary).Children(func() {
				nav.Tabs(c, &a.tab, nav.TabsProps{
					Variant: nav.TabsRounded,
					Size:    theme.Small,
					Items: []nav.TabItem{
						{Label: "概览", Icon: lucide.Gauge()},
						{Label: "实时日志", Icon: lucide.ScrollText()},
						{Label: "体检诊断", Icon: lucide.Stethoscope()},
					},
				}, nil)
			})
		})

		ui.Column(c.Key(a.tab)).Grow(1).Basis(0).MinHeight(0).MinWidth(0).Children(func() {
			switch a.tab {
			case tabOverview:
				a.overview(c, snap, inst, pad)
			case tabLogs:
				a.logsTab(c, inst, pad)
			case tabDoctor:
				a.doctorTab(c, inst, pad)
			}
		})
	})

	if a.tab != before && a.tab != tabLogs {
		a.closeLogLocked()
	}
}

func cardTitle(c *ui.Context, icon *ui.SVG, title string) {
	tk := theme.TokensOf(c)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icon).FontSize(15).TextColor(tk.TextSecondary).Shrink(0)
		ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(tk.Text).SingleLine()
	})
}

func cardBlock(c *ui.Context) ui.Element {
	return layout.Block(c, layout.BlockProps{Variant: layout.BlockOutlined})
}
