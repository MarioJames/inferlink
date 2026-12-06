package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/action"
	"github.com/lobehub/lobe-mygo/pkg/display"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/field"
	"github.com/lobehub/lobe-mygo/pkg/layout"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

const maxLogLines = 5000

type logState struct {
	forID   string
	loading bool
	stream  model.LogStream
	cancel  context.CancelFunc
	gen     int
	lines   []string
	paused  bool
	pauseAt int
	filter  string
	err     string
	ended   bool
}

func (a *AppView) logsTab(c *ui.Context, inst model.InstanceStatus, pad float32) {
	a.ensureLogLocked(c, inst.ConnectID)
	tk := theme.TokensOf(c)

	ui.Column(c).Fill().Padding(14, pad, 16, pad).Gap(10).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).FillWidth().Children(func() {
			field.SearchBar(c, &a.logs.filter, field.SearchBarProps{
				Placeholder: "筛选日志行…",
				Size:        theme.Small,
				Variant:     field.InputFilled,
			}).Grow(1).Basis(0).MinWidth(0)

			pauseLabel := "暂停"
			if a.logs.paused {
				pauseLabel = "继续"
			}
			if b := action.Button(c, pauseLabel, action.ButtonProps{Size: theme.Small}); b.Clicked() {
				a.logs.paused = !a.logs.paused
				if a.logs.paused {
					a.logs.pauseAt = len(a.logs.lines)
				}
			}
			if b := action.Button(c, "清空视图", action.ButtonProps{Size: theme.Small}); b.Clicked() {
				a.logs.lines = nil
				a.logs.pauseAt = 0
			}
		})

		ui.Row(c).Gap(8).AlignItems(ui.Center).FillWidth().Wrap().Children(func() {
			switch {
			case a.logs.paused:
				display.Tag(c, "已暂停", display.TagProps{Color: display.TagWarning, Size: theme.Small})
			case a.logs.loading:
				feedback.Spin(c, feedback.SpinProps{Size: theme.Small}, nil)
				display.Tag(c, "连接中…", display.TagProps{Color: display.TagProcessing, Size: theme.Small})
			case a.logs.err != "":
				display.Tag(c, "连接失败", display.TagProps{Color: display.TagError, Size: theme.Small})
			case a.logs.stream != nil:
				display.Tag(c, "实时", display.TagProps{Color: display.TagSuccess, Size: theme.Small})
			case a.logs.ended:
				display.Tag(c, "日志流已结束", display.TagProps{Color: display.TagColor(""), Size: theme.Small})
			}
			ui.Text(c, fmt.Sprintf("%d 行 · inferlink logs %s -n 100 -f", len(a.visibleLogLines()), inst.ConnectID)).
				FontSize(11).TextColor(tk.TextTertiary).SingleLine()
		})

		if a.logs.err != "" {
			feedback.Alert(c, "无法打开实时日志", feedback.AlertProps{
				Type:        feedback.Error,
				Description: a.logs.err,
				Selectable:  true,
			})
			if b := action.Button(c, "重新连接", action.ButtonProps{Size: theme.Small}); b.Clicked() {
				a.logs.err = ""
				a.logs.forID = ""
				a.logs.lines = nil
				a.ensureLogLocked(c, inst.ConnectID)
			}
			return
		}

		body := layout.ScrollArea(c, layout.ScrollAreaProps{Direction: layout.Vertical, Fade: true}, func() {
			ui.Column(c).Padding(10).Gap(1).FillWidth().Children(func() {
				lines := a.visibleLogLines()
				if len(lines) == 0 {
					title := emptyLogTitle(a.logs.filter)
					desc := "日志来自 inferlink logs -f 管道；新的输出会自动追加。"
					if a.logs.loading {
						title = "正在连接日志流…"
						desc = "正在启动 inferlink logs -n 100 -f，稍后会显示实时输出。"
					}
					ui.Column(c).Padding(20).Children(func() {
						display.Empty(c, display.EmptyProps{
							Title:       title,
							Description: desc,
						})
					})
					return
				}
				for _, line := range lines {
					ui.Text(c, line).Font("monospace").FontSize(11.5).
						TextColor(logLineColor(tk, line)).Selectable()
				}
			})
		})
		body.Grow(1).Basis(0).MinHeight(0).MinWidth(0)
	})
}

func emptyLogTitle(filter string) string {
	if strings.TrimSpace(filter) != "" {
		return "没有匹配的日志行"
	}
	return "暂无日志输出"
}

func (a *AppView) visibleLogLines() []string {
	lines := a.logs.lines
	if a.logs.paused {
		n := min(a.logs.pauseAt, len(lines))
		lines = lines[:n]
	}
	filter := strings.ToLower(strings.TrimSpace(a.logs.filter))
	if filter == "" {
		return lines
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), filter) {
			out = append(out, line)
		}
	}
	return out
}

func logLineColor(tk *theme.Tokens, line string) ui.Color {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "panic"), strings.Contains(lower, "error"),
		strings.Contains(lower, "失败"), strings.Contains(lower, "refused"),
		strings.Contains(lower, "不可达"), strings.Contains(lower, "fatal"):
		return tk.Error
	case strings.Contains(lower, "warn"), strings.Contains(lower, "警告"),
		strings.Contains(lower, "重试"), strings.Contains(lower, "timeout"):
		return tk.Warning
	default:
		return tk.TextSecondary
	}
}

func (a *AppView) ensureLogLocked(c *ui.Context, connectID string) {
	if connectID == "" || a.logs.forID == connectID {
		return
	}
	a.closeLogLocked()
	a.logs.forID = connectID
	a.logs.loading = true
	gen := a.logs.gen
	ctx, cancel := context.WithCancel(context.Background())
	a.logs.cancel = cancel

	go func() {
		stream, err := a.ctrl.OpenLogStream(ctx, connectID, 100)

		a.mu.Lock()
		if gen != a.logs.gen {
			a.mu.Unlock()
			if stream != nil {
				_ = stream.Close()
			}
			return
		}
		a.logs.loading = false
		if err != nil {
			a.logs.err = err.Error()
			a.mu.Unlock()
			if stream != nil {
				_ = stream.Close()
			}
			c.Invalidate()
			return
		}
		a.logs.stream = stream
		a.mu.Unlock()
		c.Invalidate()

		if stream == nil {
			a.mu.Lock()
			if gen == a.logs.gen {
				a.logs.ended = true
			}
			a.mu.Unlock()
			return
		}

		for {
			select {
			case <-ctx.Done():
				return
			case line, ok := <-stream.Lines():
				if !ok {
					a.mu.Lock()
					if gen == a.logs.gen {
						a.logs.stream = nil
						a.logs.ended = true
					}
					a.mu.Unlock()
					c.Invalidate()
					return
				}
				a.mu.Lock()
				if gen == a.logs.gen {
					a.logs.lines = append(a.logs.lines, line)
					if len(a.logs.lines) > maxLogLines {
						drop := len(a.logs.lines) - maxLogLines
						a.logs.lines = append([]string(nil), a.logs.lines[drop:]...)
						a.logs.pauseAt = max(0, a.logs.pauseAt-drop)
					}
				}
				a.mu.Unlock()
				c.Invalidate()
			}
		}
	}()
}

func (a *AppView) closeLogLocked() {
	a.logs.gen++
	if a.logs.cancel != nil {
		a.logs.cancel()
		a.logs.cancel = nil
	}
	stream := a.logs.stream
	a.logs.stream = nil
	a.logs.loading = false
	a.logs.forID = ""
	a.logs.lines = nil
	a.logs.paused = false
	a.logs.pauseAt = 0
	a.logs.filter = ""
	a.logs.err = ""
	a.logs.ended = false
	if stream != nil {
		go func() { _ = stream.Close() }()
	}
}
