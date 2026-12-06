package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/cli"
	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/MarioJames/inferlink/desktop/internal/monitor"
	appui "github.com/MarioJames/inferlink/desktop/internal/ui"
	"github.com/MarioJames/inferlink/desktop/internal/upstreammgr"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	appName = "inferlink Desktop"
	trayID  = "inferlink-desktop"
)

const usage = `inferlink Desktop

用法：
  inferlink-desktop [--cli <path>] [--state-root <dir>] [--start-hidden]

选项：
  --cli <path>         inferlink 可执行文件路径（覆盖自动查找）
  --state-root <dir>   inferlink 状态根目录（覆盖 CLI 默认值）
  --start-hidden       启动后只显示托盘图标，不打开主窗口
`

type options struct {
	cliPath     string
	stateRoot   string
	startHidden bool
}

func parseOptions(args []string) (options, error) {
	fs := flag.NewFlagSet("inferlink-desktop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() { fmt.Fprint(io.Discard, usage) }

	var opts options
	fs.StringVar(&opts.cliPath, "cli", "", "inferlink 可执行文件路径")
	fs.StringVar(&opts.stateRoot, "state-root", "", "inferlink 状态根目录")
	fs.BoolVar(&opts.startHidden, "start-hidden", false, "启动后只显示托盘图标")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		return options{}, fmt.Errorf("未知参数：%s", strings.Join(fs.Args(), " "))
	}
	return opts, nil
}

func main() {
	opts, err := parseOptions(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(os.Stdout, usage)
			return
		}
		fmt.Fprintf(os.Stderr, "inferlink-desktop: %v\n%s", err, usage)
		os.Exit(2)
	}

	mygo.App.SetName(appName)
	if !mygo.App.RequestSingleInstanceLock() {
		// Another instance received our command line and restored its window.
		return
	}

	app := newDesktopApp(opts)
	mygo.App.OnSecondInstance(func([]string, string) { app.openMain("") })
	mygo.App.OnNotificationClick(app.handleNotificationClick)
	// An application quit (SIGTERM, App.Quit, OS session end) must close the
	// window instead of letting the close handler hide it to the tray.
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { app.quitting.Store(true) })
	mygo.App.OnQuit(app.cleanup)
	mygo.App.WhenReady(app.start)

	if err := mygo.App.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "inferlink-desktop: %v\n", err)
		os.Exit(1)
	}
}

type desktopApp struct {
	opts options

	client     *cli.Client
	monitor    *monitor.Monitor
	upstream   *upstreammgr.Manager
	controller *desktopController
	view       *appui.AppView

	stateMu       sync.Mutex
	window        *mygo.Window
	flyout        *mygo.Window
	tray          *mygo.Tray
	pendingOpen   bool
	pendingSelect string
	lastMenuKey   string

	notifications bool
	quitting      atomic.Bool
	cleanupOnce   sync.Once
}

func newDesktopApp(opts options) *desktopApp {
	return &desktopApp{opts: opts}
}

// start runs on the MyGo main thread after the application is ready. It never
// aborts because the CLI is missing: a missing binary still yields a usable
// desktop shell that explains the compatibility problem.
func (a *desktopApp) start() {
	binaryPath, resolveErr := cli.ResolveBinary(a.opts.cliPath)
	a.client = cli.NewClient(binaryPath, a.opts.stateRoot)
	a.upstream = upstreammgr.New("")
	a.monitor = monitor.New(a.client, a.upstream, monitor.Options{})

	controller := newDesktopController(a.client, a.monitor, a.upstream)
	if resolveErr != nil {
		controller.binaryErr = fmt.Errorf("%w：%v", errCLIUnavailable, resolveErr)
	}
	a.controller = controller
	a.view = appui.NewAppView(controller)
	// Connect's optional autostart step can fail after pairing succeeded. The
	// view queues its own success toast as soon as Connect returns, so delay the
	// warning slightly to keep that failure visible instead of overwritten.
	controller.notify = func(kind, message string) {
		if a.view == nil {
			return
		}
		time.AfterFunc(700*time.Millisecond, func() {
			if a.view != nil && !a.quitting.Load() {
				a.view.NotifyToast(kind, message)
			}
		})
	}
	controller.openMain = a.openMain
	controller.quit = a.quitDesktop

	a.notifications = mygo.NotificationsSupported()

	a.createWindow()
	a.createTray()

	a.monitor.Subscribe(a.handleSnapshot)
	a.monitor.OnTransition(a.handleTransition)
	a.monitor.Start(context.Background())

	if resolveErr != nil {
		a.view.NotifyToast("error", "inferlink CLI 不可用："+resolveErr.Error())
	}
	a.applyStartVisibility()
}

func (a *desktopApp) createWindow() {
	win := mygo.NewWindow(mygo.WindowOptions{
		Title:     appName,
		Width:     1040,
		Height:    700,
		MinWidth:  860,
		MinHeight: 580,
		Hidden:    true,
		Content:   ui.View(a.view.MainView),
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		if a.quitting.Load() {
			return
		}
		// Closing the window only hides it: the tray keeps the app running,
		// and the inferlink daemons keep their tunnels online.
		e.PreventDefault()
		win.Hide()
	})
	_ = win.SetIcon(appWindowIcon())

	a.stateMu.Lock()
	a.window = win
	a.stateMu.Unlock()
}

func (a *desktopApp) createTray() bool {
	snap := a.controller.Snapshot()
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:      trayID,
		Icon:    healthIcon(snap.OverallHealth()),
		ToolTip: trayTooltip(snap),
		Menu:    mygo.NewMenu(buildTrayMenuItems(snap, a.trayActions())),
	})
	if err != nil {
		log.Printf("inferlink-desktop: 创建托盘图标失败：%v", err)
		return false
	}
	a.stateMu.Lock()
	a.tray = tray
	a.lastMenuKey = trayMenuKey(snap)
	a.stateMu.Unlock()
	return true
}

func (a *desktopApp) applyStartVisibility() {
	a.stateMu.Lock()
	win := a.window
	pendingOpen := a.pendingOpen
	pending := a.pendingSelect
	a.pendingOpen = false
	a.pendingSelect = ""
	a.stateMu.Unlock()
	if win == nil {
		return
	}
	if pendingOpen || pending != "" {
		if pending != "" {
			a.view.SelectInstance(pending)
		}
		win.Restore()
		win.Show()
		win.Focus()
		return
	}
	if !a.opts.startHidden {
		win.Show()
		return
	}
	// Without a tray icon the hidden window would be unreachable, so fall back
	// to opening it rather than leaving the app invisible.
	a.stateMu.Lock()
	tray := a.tray
	a.stateMu.Unlock()
	if tray == nil {
		win.Show()
	}
}

func (a *desktopApp) openMain(connectID string) {
	a.stateMu.Lock()
	win := a.window
	if win == nil {
		a.pendingOpen = true
		if connectID != "" {
			a.pendingSelect = connectID
		}
		a.stateMu.Unlock()
		return
	}
	a.stateMu.Unlock()

	mygo.RunOnMain(func() {
		if a.quitting.Load() {
			return
		}
		if connectID != "" && a.view != nil {
			a.view.SelectInstance(connectID)
		}
		win.Restore()
		win.Show()
		win.Focus()
	})
}

func (a *desktopApp) showFlyout() {
	a.stateMu.Lock()
	if a.quitting.Load() {
		a.stateMu.Unlock()
		return
	}
	if a.flyout != nil {
		flyout := a.flyout
		a.stateMu.Unlock()
		flyout.Show()
		flyout.Focus()
		return
	}
	tray := a.tray
	if tray == nil || a.view == nil {
		a.stateMu.Unlock()
		return
	}
	flyout := mygo.NewFlyout(mygo.FlyoutOptions{
		Tray:      tray,
		Content:   ui.View(a.view.FlyoutView),
		Width:     380,
		Height:    440,
		Focusable: true,
		Shadow:    true,
	})
	// A dismissed flyout is destroyed rather than hidden; forget it so the
	// next tray click builds a new one.
	flyout.OnClosed(func() {
		a.stateMu.Lock()
		if a.flyout == flyout {
			a.flyout = nil
		}
		a.stateMu.Unlock()
	})
	a.flyout = flyout
	a.stateMu.Unlock()

	flyout.Show()
	flyout.Focus()
}

// handleSnapshot repaints the native UI and refreshes the tray on every monitor
// publish. The work is marshalled through Window.Update so a polling goroutine
// never blocks the main thread (or the reverse during shutdown).
func (a *desktopApp) handleSnapshot(snap model.Snapshot) {
	if a.quitting.Load() {
		return
	}
	a.stateMu.Lock()
	win := a.window
	flyout := a.flyout
	tray := a.tray
	a.stateMu.Unlock()
	if win == nil {
		return
	}

	win.Update(func() {
		if flyout != nil {
			flyout.Invalidate()
		}
		if tray == nil {
			return
		}
		icon := healthIcon(snap.OverallHealth())
		_ = tray.SetIcon(icon, false)
		tray.SetToolTip(trayTooltip(snap))
		key := trayMenuKey(snap)
		if key == a.lastMenuKey {
			return
		}
		a.lastMenuKey = key
		tray.SetMenu(mygo.NewMenu(buildTrayMenuItems(snap, a.trayActions())))
	})
}

func (a *desktopApp) handleTransition(tr model.StateTransition) {
	if a.quitting.Load() || !a.notifications {
		return
	}
	notification := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "inferlink-" + tr.ConnectID,
		Title: tr.Title,
		Body:  tr.Body,
		Group: "inferlink",
		Image: healthIcon(tr.To),
	})
	go func() {
		if err := notification.Show(); err != nil {
			log.Printf("inferlink-desktop: 显示通知失败：%v", err)
		}
	}()
}

func (a *desktopApp) handleNotificationClick(id string) {
	connectID, ok := strings.CutPrefix(id, "inferlink-")
	if !ok {
		return
	}
	a.openMain(connectID)
}

func (a *desktopApp) runAction(action, success string, fn func() error) {
	go func() {
		err := fn()
		if a.view == nil {
			return
		}
		if err != nil {
			a.view.NotifyToast("error", action+"失败："+err.Error())
			return
		}
		if success != "" {
			a.view.NotifyToast("success", success)
		}
	}()
}

// quitDesktop stops desktop-owned resources only. It never stops the inferlink
// tunnel daemons: those are user-visible services and stay online.
func (a *desktopApp) quitDesktop() {
	if !a.quitting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		a.cleanup()
		mygo.RunOnMain(func() {
			a.stateMu.Lock()
			win, flyout, tray := a.window, a.flyout, a.tray
			a.stateMu.Unlock()

			if flyout != nil {
				flyout.Close()
			}
			if win != nil {
				win.Close()
			}
			if tray != nil {
				tray.Destroy()
				a.stateMu.Lock()
				a.tray = nil
				a.stateMu.Unlock()
			}
			mygo.App.Quit()
		})
	}()
}

func (a *desktopApp) cleanup() {
	a.cleanupOnce.Do(func() {
		if a.monitor != nil {
			a.monitor.Stop()
		}
		if a.upstream != nil {
			_ = a.upstream.Close()
		}
	})
}
