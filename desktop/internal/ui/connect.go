package ui

import (
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/choice"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/field"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

type connectState struct {
	open      bool
	paste     string
	name      string
	server    string
	token     string
	upstream  string
	autostart bool
	parseErr  string
	err       string
}

func (a *AppView) openConnectDrawerLocked() {
	a.connect.open = true
	a.connect.err = ""
	a.connect.parseErr = ""
}

func (a *AppView) connectDrawer(c *ui.Context) {
	tk := theme.TokensOf(c)
	busy := a.busy["connect"]

	feedback.Drawer(c, &a.connect.open, feedback.DrawerProps{
		Title: "新增隧道连接",
		Size:  430,
		Footer: func() {
			if action.Button(c, "取消", action.ButtonProps{}).Clicked() {
				a.connect.open = false
			}
			label := "校验并连接"
			if busy {
				label = "连接中…"
			}
			b := action.Button(c, label, action.ButtonProps{Variant: action.Primary})
			b.Disabled(busy)
			if b.Clicked() {
				a.submitConnect(c)
			}
		},
	}, func() {
		ui.Column(c).Gap(14).Children(func() {
			ui.Text(c, "粘贴管理端给出的整条命令可自动拆解字段，也可以直接填写下方表单。").
				FontSize(12).TextColor(tk.TextSecondary)

			formLabel(c, "快速粘贴连接命令", false, "")
			field.TextArea(c, &a.connect.paste, field.TextAreaProps{
				Variant:     field.InputOutlined,
				Placeholder: "粘贴 inferlink connect --server ... --token ... --upstream ...",
				MinRows:     3,
				MaxRows:     6,
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if b := action.Button(c, "解析命令", action.ButtonProps{Size: theme.Small}); b.Clicked() {
					a.parseConnectCommand()
				}
				ui.Text(c, "自动拆解 --server / --token / --upstream / --name").FontSize(11).TextColor(tk.TextTertiary)
			})
			if a.connect.parseErr != "" {
				feedback.Alert(c, "命令解析失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: a.connect.parseErr,
					Selectable:  true,
				})
			}

			ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary)

			formLabel(c, "实例别名（可选）", false, "留空时使用 connectId 作为显示名")
			field.Input(c, &a.connect.name, field.InputProps{
				Variant:     field.InputOutlined,
				Placeholder: "例如 local-vllm",
			})

			formLabel(c, "中继地址（--server）", true, "例如 https://124.174.70.107/inferlink")
			field.Input(c, &a.connect.server, field.InputProps{
				Variant:     field.InputOutlined,
				Placeholder: "https://relay.example/inferlink",
			})

			formLabel(c, "配对令牌（--token）", true, "令牌经 stdin 传给 CLI，不进入 argv、界面日志或截图文本")
			field.InputPassword(c, &a.connect.token, field.InputProps{
				Variant:     field.InputOutlined,
				Placeholder: "tw1.xxx...",
			})

			formLabel(c, "上游推理地址（--upstream）", true, "例如 vLLM / Ollama 的本地监听地址")
			field.Input(c, &a.connect.upstream, field.InputProps{
				Variant:     field.InputOutlined,
				Placeholder: "http://127.0.0.1:8000",
			})

			ui.Row(c).Gap(12).AlignItems(ui.Center).FillWidth().Children(func() {
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, "配对后开启开机自启").FontSize(12).TextColor(tk.Text)
					ui.Text(c, "调用 inferlink install --json 安装 systemd --user 单元").FontSize(11).TextColor(tk.TextTertiary)
				})
				choice.Switch(c, &a.connect.autostart, choice.SwitchProps{Size: theme.Middle})
			})

			if a.connect.err != "" {
				feedback.Alert(c, "连接失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: a.connect.err,
					Selectable:  true,
				})
			}
		})
	})
}

func (a *AppView) parseConnectCommand() {
	req, err := model.ParseConnectCommand(a.connect.paste)
	if err != nil {
		a.connect.parseErr = err.Error()
		return
	}
	a.connect.parseErr = ""
	if req.Server != "" {
		a.connect.server = req.Server
	}
	if req.Token != "" {
		a.connect.token = req.Token
	}
	if req.Upstream != "" {
		a.connect.upstream = req.Upstream
	}
	if req.Name != "" {
		a.connect.name = req.Name
	}
}

func (a *AppView) submitConnect(c *ui.Context) {
	if a.busy["connect"] {
		return
	}
	server := strings.TrimSpace(a.connect.server)
	token := strings.TrimSpace(a.connect.token)
	upstream := strings.TrimSpace(a.connect.upstream)
	name := strings.TrimSpace(a.connect.name)
	if server == "" || token == "" || upstream == "" {
		a.connect.err = "请填写中继地址、配对令牌与上游推理地址。"
		return
	}
	a.connect.err = ""
	req := model.ConnectRequest{
		Server:          server,
		Token:           token,
		Upstream:        upstream,
		Name:            name,
		Daemon:          true,
		EnableAutostart: a.connect.autostart,
	}
	var result model.ConnectResult
	a.startAction(c, "connect", func() error {
		res, err := a.ctrl.Connect(req)
		result = res
		if err == nil && res.Error != nil {
			err = res.Error
		}
		return err
	}, func(err error) {
		if err != nil {
			a.connect.err = err.Error()
			a.setToastLocked("error", "连接失败："+err.Error())
			return
		}
		a.connect.open = false
		a.connect.token = ""
		a.connect.paste = ""
		a.connect.err = ""
		a.connect.parseErr = ""
		if result.ConnectID != "" {
			a.setSelectionLocked(result.ConnectID)
		}
		a.setToastLocked("success", "隧道连接已建立")
	})
}

func formLabel(c *ui.Context, label string, required bool, hint string) {
	tk := theme.TokensOf(c)
	ui.Column(c).Gap(5).Children(func() {
		ui.Row(c).Gap(3).AlignItems(ui.Center).Children(func() {
			ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(tk.Text)
			if required {
				ui.Text(c, "*").FontSize(12).TextColor(tk.Error)
			}
		})
		if hint != "" {
			ui.Text(c, hint).FontSize(11).TextColor(tk.TextTertiary)
		}
	})
}
