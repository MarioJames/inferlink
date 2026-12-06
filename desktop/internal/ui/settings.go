package ui

import (
	"fmt"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/code"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

func (a *AppView) settingsModal(c *ui.Context, snap model.Snapshot) {
	tk := theme.TokensOf(c)
	feedback.Modal(c, &a.settingsOpen, feedback.ModalProps{
		Title:    "设置与版本",
		Width:    560,
		NoFooter: true,
	}, func() {
		ui.Column(c).Gap(14).Children(func() {
			version := "未读取"
			commit := "—"
			build := "—"
			platform := "—"
			contract := "—"
			if v := snap.CLIVersion; v != nil {
				version = v.Version
				if v.Commit != "" {
					commit = v.Commit
				}
				if v.BuildDate != "" {
					build = v.BuildDate
				}
				platform = fmt.Sprintf("%s / %s · %s", v.OS, v.Arch, v.GoVersion)
				contract = fmt.Sprint(v.JSONContractVersion)
			}

			ui.Text(c, "桌面端只通过 inferlink CLI 的 --json 契约读取和操作实例，不直接读写状态目录。").
				FontSize(12).TextColor(tk.TextSecondary)
			if snap.CLICompatError != "" {
				feedback.Alert(c, "CLI 兼容性检查失败", feedback.AlertProps{
					Type:        feedback.Error,
					Description: snap.CLICompatError,
					Selectable:  true,
				})
			}

			ui.Column(c).Gap(9).Children(func() {
				settingRow(c, "inferlink CLI", valueOr(snap.CLIPath, "未找到"))
				settingRow(c, "CLI 版本", version)
				settingRow(c, "JSON 契约版本", contract)
				settingRow(c, "提交", commit)
				settingRow(c, "构建时间", build)
				settingRow(c, "运行平台", platform)
				sync := "尚未同步"
				if !snap.LastSyncAt.IsZero() {
					sync = snap.LastSyncAt.Local().Format("2006-01-02 15:04:05")
				}
				check := "尚未探活"
				if !snap.LastCheckAt.IsZero() {
					check = snap.LastCheckAt.Local().Format("2006-01-02 15:04:05")
				}
				settingRow(c, "上次同步", sync)
				settingRow(c, "上次探活", check)
			})

			ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary)
			if snap.CLIPath != "" {
				code.Snippet(c, snap.CLIPath, code.SnippetProps{Variant: code.Filled})
			}
			ui.Row(c).Justify(ui.End).Children(func() {
				if action.Button(c, "关闭", action.ButtonProps{Variant: action.Filled}).Clicked() {
					a.settingsOpen = false
				}
			})
		})
	})
}

func settingRow(c *ui.Context, label, value string) {
	tk := theme.TokensOf(c)
	ui.Row(c).Gap(12).AlignItems(ui.Center).FillWidth().Children(func() {
		ui.Column(c).Width(112).Shrink(0).Children(func() {
			ui.Text(c, label).FontSize(12).TextColor(tk.TextTertiary)
		})
		ui.Text(c, value).FontSize(12).TextColor(tk.Text).SingleLine().Grow(1).Basis(0).MinWidth(0)
	})
}
