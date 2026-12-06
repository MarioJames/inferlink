package ui

import (
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/field"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

type bindingState struct {
	open      bool
	connectID string
	existing  bool
	mode      int
	label     string
	command   string
	workDir   string
	unit      string
	err       string
}

func (a *AppView) openBindingDrawerLocked(connectID string, binding *model.UpstreamBinding) {
	a.binding.open = true
	a.binding.connectID = connectID
	a.binding.existing = binding != nil
	a.binding.mode = 0
	a.binding.label = ""
	a.binding.command = ""
	a.binding.workDir = ""
	a.binding.unit = ""
	a.binding.err = ""
	if binding != nil {
		if binding.Mode == model.UpstreamModeSystemdUser {
			a.binding.mode = 1
		}
		a.binding.label = binding.Label
		a.binding.command = binding.Command
		a.binding.workDir = binding.WorkDir
		a.binding.unit = binding.Unit
	}
}

func (a *AppView) bindingDrawer(c *ui.Context) {
	tk := theme.TokensOf(c)
	saving := a.busy["binding-save"]
	removing := a.busy["binding-delete"]

	feedback.Drawer(c, &a.binding.open, feedback.DrawerProps{
		Title: "绑定本地推理服务",
		Size:  430,
		Footer: func() {
			if a.binding.existing {
				label := "移除绑定"
				if removing {
					label = "移除中…"
				}
				b := action.Button(c, label, action.ButtonProps{Variant: action.Text})
				b.TextColor(tk.Error).Disabled(removing || saving)
				if b.Clicked() {
					a.deleteBinding(c)
				}
			}
			if action.Button(c, "取消", action.ButtonProps{}).Clicked() {
				a.binding.open = false
			}
			label := "保存绑定"
			if saving {
				label = "保存中…"
			}
			b := action.Button(c, label, action.ButtonProps{Variant: action.Primary})
			b.Disabled(saving || removing)
			if b.Clicked() {
				a.saveBinding(c)
			}
		},
	}, func() {
		ui.Column(c).Gap(14).Children(func() {
			ui.Text(c, "绑定后可在实例详情与托盘弹层中一键启动、停止或重启本地推理服务。未绑定命令时仍会持续监控上游状态。").
				FontSize(12).TextColor(tk.TextSecondary)

			formLabel(c, "启动方式", true, "")
			action.Segmented(c, &a.binding.mode, []string{"自定义命令", "systemd --user"}, action.SegmentedProps{
				Variant: action.SegmentedOutlined,
				Block:   true,
				Size:    theme.Middle,
			})

			formLabel(c, "绑定名称（可选）", false, "")
			field.Input(c, &a.binding.label, field.InputProps{
				Variant:     field.InputOutlined,
				Placeholder: "例如 本地 vLLM",
			})

			if a.binding.mode == 0 {
				formLabel(c, "启动命令", true, "命令在用户 shell 中执行，环境变量与资源限制按你的 shell 配置生效")
				field.TextArea(c, &a.binding.command, field.TextAreaProps{
					Variant:     field.InputOutlined,
					Placeholder: "vllm serve Qwen/Qwen2.5-72B-Instruct --port 8000",
					MinRows:     2,
					MaxRows:     5,
				})
				formLabel(c, "工作目录（可选）", false, "")
				field.Input(c, &a.binding.workDir, field.InputProps{
					Variant:     field.InputOutlined,
					Placeholder: "/home/me/models",
				})
			} else {
				formLabel(c, "systemd --user 单元名", true, "例如 vllm.service；桌面端调用 systemctl --user start/stop")
				field.Input(c, &a.binding.unit, field.InputProps{
					Variant:     field.InputOutlined,
					Placeholder: "vllm.service",
				})
			}

			if a.binding.err != "" {
				feedback.Alert(c, "绑定操作失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: a.binding.err,
					Selectable:  true,
				})
			}
		})
	})
}

func (a *AppView) saveBinding(c *ui.Context) {
	if a.busy["binding-save"] {
		return
	}
	mode := model.UpstreamModeCommand
	if a.binding.mode == 1 {
		mode = model.UpstreamModeSystemdUser
	}
	binding := model.UpstreamBinding{
		ConnectID: a.binding.connectID,
		Mode:      mode,
		Label:     strings.TrimSpace(a.binding.label),
	}
	switch mode {
	case model.UpstreamModeSystemdUser:
		binding.Unit = strings.TrimSpace(a.binding.unit)
		if binding.Unit == "" {
			a.binding.err = "请填写 systemd --user 单元名。"
			return
		}
	case model.UpstreamModeCommand:
		binding.Command = strings.TrimSpace(a.binding.command)
		binding.WorkDir = strings.TrimSpace(a.binding.workDir)
		if binding.Command == "" {
			a.binding.err = "请填写本地推理服务的启动命令。"
			return
		}
	}
	a.binding.err = ""
	a.startAction(c, "binding-save", func() error {
		return a.ctrl.SaveUpstreamBinding(binding)
	}, func(err error) {
		if err != nil {
			a.binding.err = err.Error()
			a.setToastLocked("error", "保存绑定失败："+err.Error())
			return
		}
		a.binding.open = false
		a.setToastLocked("success", "本地推理服务绑定已保存")
	})
}

func (a *AppView) deleteBinding(c *ui.Context) {
	if a.busy["binding-delete"] {
		return
	}
	connectID := a.binding.connectID
	a.binding.err = ""
	a.startAction(c, "binding-delete", func() error {
		return a.ctrl.DeleteUpstreamBinding(connectID)
	}, func(err error) {
		if err != nil {
			a.binding.err = err.Error()
			a.setToastLocked("error", "移除绑定失败："+err.Error())
			return
		}
		a.binding.open = false
		a.setToastLocked("success", "本地推理服务绑定已移除")
	})
}
