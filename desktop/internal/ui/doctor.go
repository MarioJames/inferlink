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

func (a *AppView) doctorTab(c *ui.Context, inst model.InstanceStatus, pad float32) {
	tk := theme.TokensOf(c)
	key := a.stateKey("doctor", inst.ConnectID)
	busy := a.busy[key]
	report := a.doctor
	if a.doctorFor != inst.ConnectID {
		report = nil
	}

	ui.Column(c).Fill().Padding(14, pad, 16, pad).Gap(12).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().FillWidth().Children(func() {
			label := "重新体检"
			if busy {
				label = "体检中…"
				feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
			}
			b := action.Button(c, label, action.ButtonProps{Variant: action.Primary, Size: theme.Small})
			b.Disabled(busy)
			if b.Clicked() {
				a.runDoctor(c, inst.ConnectID)
			}

			copyBtn := action.Button(c, "复制诊断摘要", action.ButtonProps{Size: theme.Small})
			if copyBtn.Clicked() {
				if report == nil {
					a.setToastLocked("warning", "尚未运行体检，暂无可复制的诊断摘要")
				} else {
					a.copyLocked(c, doctorSummary(report), "诊断摘要已复制")
				}
			}
			ui.Box(c).Grow(1)
			ui.Text(c, "cert · state · process · relay · upstream").FontSize(11).TextColor(tk.TextTertiary).SingleLine()
		})

		if a.doctorErr != "" {
			feedback.Alert(c, "体检执行失败", feedback.AlertProps{
				Type:        feedback.Error,
				Description: a.doctorErr,
				Selectable:  true,
			})
		}

		if report == nil {
			ui.Column(c).FillWidth().Padding(24, 8).Children(func() {
				display.Empty(c, display.EmptyProps{
					Icon:        lucide.Stethoscope(),
					Title:       "尚未运行体检",
					Description: "一次性检查证书、状态目录、进程、中继可达性与上游推理服务，并给出一键复制的脱敏摘要。",
					Action: func() {
						if b := action.Button(c, "运行五项体检", action.ButtonProps{}); b.Clicked() {
							a.runDoctor(c, inst.ConnectID)
						}
					},
				})
			})
			return
		}

		layout.ScrollArea(c, layout.ScrollAreaProps{Direction: layout.Vertical, Fade: true}, func() {
			ui.Column(c).Gap(10).Padding(0, 0, 24, 0).FillWidth().Children(func() {
				a.doctorOverall(c, report)
				ui.Column(c).FillWidth().Children(func() {
					for i, check := range report.Checks {
						if i > 0 {
							ui.Box(c).Height(1).FillWidth().Background(tk.BorderSecondary)
						}
						a.doctorCheck(c, check)
					}
				})
			})
		}).Grow(1).Basis(0).MinHeight(0).MinWidth(0)
	})
}

func (a *AppView) runDoctor(c *ui.Context, connectID string) {
	key := a.stateKey("doctor", connectID)
	a.doctorErr = ""
	a.startAction(c, key, func() error {
		report, err := a.ctrl.RunDoctor(connectID)
		if err == nil {
			a.mu.Lock()
			a.doctor = &report
			a.doctorFor = connectID
			a.mu.Unlock()
		}
		return err
	}, func(err error) {
		if err != nil {
			a.doctorErr = err.Error()
			a.setToastLocked("error", "体检失败："+err.Error())
			return
		}
		a.setToastLocked("success", "体检完成")
	})
}

func (a *AppView) doctorOverall(c *ui.Context, report *model.DoctorReport) {
	kind := feedback.Success
	title := "五项体检通过"
	desc := fmt.Sprintf("connectId %s · 状态目录 %s", report.ConnectID, report.StateDir)
	if !report.OK {
		hasFail := false
		for _, check := range report.Checks {
			if strings.EqualFold(check.Status, "fail") {
				hasFail = true
				break
			}
		}
		kind = feedback.Warning
		title = "体检发现问题"
		if hasFail {
			kind = feedback.Error
		}
	}
	feedback.Alert(c, title, feedback.AlertProps{Type: kind, Description: desc, Selectable: true})
}

func (a *AppView) doctorCheck(c *ui.Context, check model.DoctorCheck) {
	tk := theme.TokensOf(c)
	label, color := checkStatusLabel(check.Status)
	ui.Row(c).Gap(12).AlignItems(ui.Start).FillWidth().Padding(8, 0).Children(func() {
		ui.Column(c).Width(82).Shrink(0).Children(func() {
			ui.Text(c, check.Name).Font("monospace").FontSize(12).FontWeight(600).TextColor(tk.Text).SingleLine()
		})
		ui.Column(c).Width(58).Shrink(0).Children(func() {
			display.Tag(c, label, display.TagProps{Color: color, Size: theme.Small})
		})
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Children(func() {
			ui.Text(c, check.Detail).FontSize(12).TextColor(tk.TextSecondary).Selectable()
		})
	})
}

func doctorSummary(report *model.DoctorReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "inferlink 体检报告\n")
	fmt.Fprintf(&b, "connectId: %s\n", report.ConnectID)
	fmt.Fprintf(&b, "stateDir: %s\n", report.StateDir)
	result := "通过"
	if !report.OK {
		result = "发现问题"
	}
	fmt.Fprintf(&b, "结果: %s\n", result)
	for _, check := range report.Checks {
		fmt.Fprintf(&b, "- %s [%s] %s\n", check.Name, strings.ToUpper(check.Status), check.Detail)
	}
	if report.UpstreamProbe != nil && report.UpstreamProbe.Detail != "" {
		fmt.Fprintf(&b, "upstreamProbe: %s (%s)\n", report.UpstreamProbe.State, report.UpstreamProbe.Detail)
	}
	return strings.TrimRight(b.String(), "\n")
}
