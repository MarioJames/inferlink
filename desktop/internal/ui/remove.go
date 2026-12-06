package ui

import (
	"errors"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/code"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

type removeState struct {
	open      bool
	connectID string
	err       string
	hint      string
	retry     bool
}

func (a *AppView) openRemoveLocked(connectID string) {
	a.remove.open = true
	a.remove.connectID = connectID
	a.remove.err = ""
	a.remove.hint = ""
	a.remove.retry = false
}

func (a *AppView) removeModal(c *ui.Context) {
	tk := theme.TokensOf(c)
	busy := a.busy[a.stateKey("remove", a.remove.connectID)]

	ok := feedback.Modal(c, &a.remove.open, feedback.ModalProps{
		Title:      "解绑并移除隧道？",
		Width:      540,
		OkText:     "确认解绑并移除",
		CancelText: "取消",
	}, func() {
		ui.Column(c).Gap(12).Children(func() {
			ui.Text(c, "将从本机删除该实例的状态目录、证书与 systemd 单元，并通知中继解绑。此操作不可撤销。远程端将立即失去隧道。").
				FontSize(13).TextColor(tk.TextSecondary)
			code.Snippet(c, a.remove.connectID, code.SnippetProps{NoCopy: true, Variant: code.Filled})

			if busy {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
					ui.Text(c, "正在解绑并清理本地状态…").FontSize(12).TextColor(tk.TextSecondary)
				})
			}

			if a.remove.err != "" {
				feedback.Alert(c, "解绑失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: a.remove.err,
					Selectable:  true,
				})
				if a.remove.hint != "" {
					ui.Text(c, a.remove.hint).FontSize(12).TextColor(tk.Warning)
				}
			}
			if a.remove.retry {
				ui.Text(c, "中继已无法完成解绑（通常是证书过期或中继不可达）。可以只清理本机状态；远程端会保留失效的配对记录。").
					FontSize(12).TextColor(tk.TextSecondary)
				b := action.Button(c, "仅清理本地状态（--local-only）", action.ButtonProps{Variant: action.Primary})
				b.Disabled(busy)
				if b.Clicked() {
					a.removeAction(c, true)
				}
			}
		})
	})
	if ok {
		a.removeAction(c, false)
	}
}

func (a *AppView) removeAction(c *ui.Context, localOnly bool) {
	connectID := a.remove.connectID
	key := a.stateKey("remove", connectID)
	if a.busy[key] {
		return
	}
	a.remove.err = ""
	a.remove.hint = ""
	a.startAction(c, key, func() error {
		res, err := a.ctrl.RemoveTunnel(connectID, localOnly)
		if err == nil && res.Error != nil {
			err = res.Error
		}
		return err
	}, func(err error) {
		if err != nil {
			var cli *model.CLIError
			if errors.As(err, &cli) && cli.Code == "UNPAIR_FAILED" {
				a.remove.retry = true
				a.remove.err = cli.Code + "：" + cli.Message
				a.remove.hint = cli.Hint
				if a.remove.hint == "" {
					a.remove.hint = "可点击「仅清理本地状态（--local-only）」继续移除本机配对。"
				}
				a.setToastLocked("error", "远程解绑失败，可选择仅清理本地状态")
				return
			}
			a.remove.err = err.Error()
			a.remove.hint = ""
			a.remove.retry = false
			a.setToastLocked("error", "解绑失败："+err.Error())
			return
		}
		a.remove.open = false
		a.remove.retry = false
		a.remove.err = ""
		a.remove.hint = ""
		if localOnly {
			a.setToastLocked("success", "本机配对状态已清理")
		} else {
			a.setToastLocked("success", "隧道已解绑并移除")
		}
	})
}
