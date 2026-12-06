package main

import (
	"fmt"
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo"
)

// trayActions are the callbacks menu items invoke. They are injected so menu
// generation can be tested without a running MyGo application.
type trayActions struct {
	showFlyout    func()
	openMain      func(connectID string)
	openConnect   func()
	startTunnel   func(connectID string)
	stopTunnel    func(connectID string)
	restartTunnel func(connectID string)
	startUpstream func(connectID string)
	stopUpstream  func(connectID string)
	quit          func()
}

// buildTrayMenuItems renders the tray menu for a snapshot. On Linux a tray icon
// has no click event, so the menu is the only tray entry point and must include
// the flyout, the main window, per-instance controls and quit.
func buildTrayMenuItems(snap model.Snapshot, actions trayActions) []*mygo.MenuItem {
	items := []*mygo.MenuItem{
		{
			ID:       "status",
			Label:    traySummary(snap),
			Disabled: true,
		},
		{
			ID:    "open-flyout",
			Label: "打开快捷面板",
			Click: noArgAction(actions.showFlyout),
		},
		{
			ID:    "open-main",
			Label: "打开主窗口",
			Click: noArgAction(func() {
				if actions.openMain != nil {
					actions.openMain("")
				}
			}),
		},
		mygo.Separator(),
	}

	if len(snap.Instances) == 0 {
		items = append(items, &mygo.MenuItem{
			ID:       "empty",
			Label:    "还没有已配对的隧道实例",
			Disabled: true,
		})
	} else {
		for _, inst := range snap.Instances {
			service := snap.UpstreamServices[inst.ConnectID]
			items = append(items, &mygo.MenuItem{
				ID:      "instance-" + inst.ConnectID,
				Label:   inst.DisplayName(),
				Type:    mygo.MenuItemSubmenu,
				Submenu: buildInstanceMenuItems(inst, service, actions),
			})
		}
	}

	items = append(items,
		mygo.Separator(),
		&mygo.MenuItem{
			ID:    "connect",
			Label: "新增隧道连接…",
			Click: noArgAction(actions.openConnect),
		},
		&mygo.MenuItem{
			ID:    "quit",
			Label: "退出桌面端",
			Click: noArgAction(actions.quit),
		},
	)
	return items
}

func buildInstanceMenuItems(inst model.InstanceStatus, service model.UpstreamServiceStatus, actions trayActions) []*mygo.MenuItem {
	items := []*mygo.MenuItem{{
		ID:       "instance-" + inst.ConnectID + "-status",
		Label:    instanceMenuStatus(inst),
		Disabled: true,
	}}

	if inst.Running {
		items = append(items,
			&mygo.MenuItem{
				ID:    "instance-" + inst.ConnectID + "-restart",
				Label: "重启隧道",
				Click: idAction(actions.restartTunnel, inst.ConnectID),
			},
			&mygo.MenuItem{
				ID:    "instance-" + inst.ConnectID + "-stop",
				Label: "停止隧道",
				Click: idAction(actions.stopTunnel, inst.ConnectID),
			},
		)
	} else {
		items = append(items, &mygo.MenuItem{
			ID:    "instance-" + inst.ConnectID + "-start",
			Label: "启动隧道",
			Click: idAction(actions.startTunnel, inst.ConnectID),
		})
	}

	if service.Bound {
		label := "启动本地推理服务"
		action := actions.startUpstream
		if service.Running {
			label = "停止本地推理服务"
			action = actions.stopUpstream
		}
		items = append(items, &mygo.MenuItem{
			ID:    "instance-" + inst.ConnectID + "-upstream",
			Label: label,
			Click: idAction(action, inst.ConnectID),
		})
	}

	items = append(items,
		mygo.Separator(),
		&mygo.MenuItem{
			ID:    "instance-" + inst.ConnectID + "-details",
			Label: "打开详情",
			Click: idAction(actions.openMain, inst.ConnectID),
		},
	)
	return items
}

func noArgAction(fn func()) func(*mygo.MenuItem, *mygo.Window) {
	if fn == nil {
		return nil
	}
	return func(*mygo.MenuItem, *mygo.Window) { fn() }
}

func idAction(fn func(string), id string) func(*mygo.MenuItem, *mygo.Window) {
	if fn == nil {
		return nil
	}
	return func(*mygo.MenuItem, *mygo.Window) { fn(id) }
}

func traySummary(snap model.Snapshot) string {
	if snap.CLICompatError != "" {
		return "inferlink CLI 不可用 · 请检查安装"
	}
	if len(snap.Instances) == 0 {
		return "共 0 个实例 · 暂无隧道"
	}
	healthy, warn, tunnelErr, stopped := 0, 0, 0, 0
	for _, inst := range snap.Instances {
		switch inst.Health() {
		case model.HealthHealthy:
			healthy++
		case model.HealthUpstreamWarn:
			warn++
		case model.HealthTunnelError:
			tunnelErr++
		case model.HealthStopped:
			stopped++
		}
	}
	parts := []string{
		fmt.Sprintf("共 %d 个实例", len(snap.Instances)),
		fmt.Sprintf("在线 %d", healthy),
	}
	if warn > 0 {
		parts = append(parts, fmt.Sprintf("上游异常 %d", warn))
	}
	if tunnelErr > 0 {
		parts = append(parts, fmt.Sprintf("隧道异常 %d", tunnelErr))
	}
	if stopped > 0 {
		parts = append(parts, fmt.Sprintf("已停止 %d", stopped))
	}
	return strings.Join(parts, " · ")
}

func trayTooltip(snap model.Snapshot) string {
	if snap.CLICompatError != "" {
		return "inferlink Desktop · inferlink CLI 不可用"
	}
	return "inferlink Desktop · " + traySummary(snap)
}

func instanceMenuStatus(inst model.InstanceStatus) string {
	label := healthMenuLabel(inst.Health())
	if inst.Health() == model.HealthUpstreamWarn && inst.UpstreamProbe != nil && inst.UpstreamProbe.State != "" {
		label += "（" + inst.UpstreamProbe.State + "）"
	}
	if inst.Running && inst.SessionsTarget > 0 {
		label += fmt.Sprintf(" · 会话 %d/%d", inst.SessionsReady, inst.SessionsTarget)
	} else if !inst.Running {
		label += " · 未运行"
	}
	return label
}

func healthMenuLabel(level model.HealthLevel) string {
	switch level {
	case model.HealthHealthy:
		return "在线"
	case model.HealthUpstreamWarn:
		return "上游异常"
	case model.HealthTunnelError:
		return "隧道异常"
	default:
		return "已停止"
	}
}

// trayMenuKey captures everything the menu shows. The tray is only rebuilt
// when this changes, so a menu the user has open is not replaced every poll.
func trayMenuKey(snap model.Snapshot) string {
	var b strings.Builder
	b.WriteString(traySummary(snap))
	b.WriteByte('\n')
	for _, inst := range snap.Instances {
		service := snap.UpstreamServices[inst.ConnectID]
		fmt.Fprintf(&b, "%s|%s|%t|%d|%d|%s|%t|%t|%s\n",
			inst.ConnectID, inst.DisplayName(), inst.Running,
			inst.SessionsReady, inst.SessionsTarget, inst.Health(),
			service.Bound, service.Running, service.LastError)
	}
	return b.String()
}

func (a *desktopApp) trayActions() trayActions {
	return trayActions{
		showFlyout: a.showFlyout,
		openMain:   a.openMain,
		openConnect: func() {
			if a.view != nil {
				a.view.OpenConnectDrawer()
			}
			a.openMain("")
		},
		startTunnel: func(connectID string) {
			a.runAction("启动隧道", "隧道已启动", func() error {
				return a.controller.StartTunnel(connectID, false)
			})
		},
		stopTunnel: func(connectID string) {
			a.runAction("停止隧道", "隧道已停止", func() error {
				return a.controller.StopTunnel(connectID, false)
			})
		},
		restartTunnel: func(connectID string) {
			a.runAction("重启隧道", "隧道已重启", func() error {
				return a.controller.RestartTunnel(connectID, false)
			})
		},
		startUpstream: func(connectID string) {
			a.runAction("启动本地推理服务", "本地推理服务已启动", func() error {
				return a.controller.StartUpstreamService(connectID)
			})
		},
		stopUpstream: func(connectID string) {
			a.runAction("停止本地推理服务", "本地推理服务已停止", func() error {
				return a.controller.StopUpstreamService(connectID)
			})
		},
		quit: a.quitDesktop,
	}
}
