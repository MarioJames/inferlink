package ui

import (
	"fmt"
	"sync"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/lobehub/lobe-mygo/pkg/feedback"
	"github.com/lobehub/lobe-mygo/pkg/theme"
)

const (
	tabOverview = iota
	tabLogs
	tabDoctor
)

// AppView renders the desktop main window and the tray flyout from one shared
// controller snapshot. All state is guarded by mu: async controller calls never
// run inside the MyGo frame callback, and their results are applied under mu
// before asking the window for another frame.
type AppView struct {
	ctrl model.Controller

	mu sync.Mutex

	// Contexts of the two windows, used only to request repaints from helpers
	// called outside a frame. ui.Context is stable for the window's lifetime.
	mainCtx   *ui.Context
	flyoutCtx *ui.Context

	selected string
	tab      int

	busy map[string]bool

	autostart      map[string]bool
	autostartKnown map[string]bool

	connect      connectState
	remove       removeState
	binding      bindingState
	settingsOpen bool

	logs logState

	doctor    *model.DoctorReport
	doctorFor string
	doctorErr string

	toast      toastState
	shownToast int
}

type toastState struct {
	seq     int
	kind    string
	message string
}

// NewAppView builds the shared view state around ctrl.
func NewAppView(ctrl model.Controller) *AppView {
	return &AppView{
		ctrl:           ctrl,
		selected:       "",
		tab:            tabOverview,
		busy:           map[string]bool{},
		autostart:      map[string]bool{},
		autostartKnown: map[string]bool{},
	}
}

// MainView renders the full desktop window. It follows the default 1040×700
// window and compacts cleanly down to 860×580.
func (a *AppView) MainView(c *ui.Context) {
	theme.Apply(c)
	snap := a.ctrl.Snapshot()

	a.mu.Lock()
	defer a.mu.Unlock()
	a.mainCtx = c
	a.reconcileLocked(snap)

	tk := theme.TokensOf(c)
	width, _ := c.Size()
	compact := width < 960

	ui.Row(c).Fill().AlignItems(ui.Stretch).Background(tk.BgLayout).Children(func() {
		a.sidebar(c, snap, compact)
		ui.Column(c).Grow(1).Basis(0).FillHeight().MinWidth(0).MinHeight(0).Children(func() {
			a.mainColumn(c, snap, compact)
		})
	})
	a.overlays(c, snap)
	a.toasts(c)
}

// FlyoutView renders the compact tray popover.
func (a *AppView) FlyoutView(c *ui.Context) {
	theme.Apply(c)
	snap := a.ctrl.Snapshot()

	a.mu.Lock()
	defer a.mu.Unlock()
	a.flyoutCtx = c
	a.reconcileLocked(snap)

	a.flyout(c, snap)
	a.toasts(c)
}

// SelectInstance focuses connectID in the main window and closes any live log
// stream that belonged to the previous instance.
func (a *AppView) SelectInstance(connectID string) {
	a.mu.Lock()
	a.setSelectionLocked(connectID)
	a.mu.Unlock()
	a.invalidateAll()
}

// OpenConnectDrawer opens the pairing drawer without requiring a frame.
func (a *AppView) OpenConnectDrawer() {
	a.mu.Lock()
	a.openConnectDrawerLocked()
	a.mu.Unlock()
	a.invalidateAll()
}

// NotifyToast queues a toast shown by the next frame of either window.
// kind is one of info, success, warning, error or loading.
func (a *AppView) NotifyToast(kind, message string) {
	if message == "" {
		return
	}
	a.mu.Lock()
	a.setToastLocked(kind, message)
	a.mu.Unlock()
	a.invalidateAll()
}

func (a *AppView) invalidateAll() {
	a.mu.Lock()
	main, flyout := a.mainCtx, a.flyoutCtx
	a.mu.Unlock()
	if main != nil {
		main.Invalidate()
	}
	if flyout != nil {
		flyout.Invalidate()
	}
}

func (a *AppView) reconcileLocked(snap model.Snapshot) {
	exists := make(map[string]bool, len(snap.Instances))
	for _, inst := range snap.Instances {
		exists[inst.ConnectID] = true
		if !a.autostartKnown[inst.ConnectID] {
			a.autostart[inst.ConnectID] = inst.SystemdActive
			a.autostartKnown[inst.ConnectID] = true
		}
	}
	for id := range a.autostartKnown {
		if !exists[id] {
			delete(a.autostartKnown, id)
			delete(a.autostart, id)
		}
	}

	if a.selected != "" && !exists[a.selected] {
		next := ""
		if len(snap.Instances) > 0 {
			next = snap.Instances[0].ConnectID
		}
		a.setSelectionLocked(next)
		return
	}
	if a.selected == "" && len(snap.Instances) > 0 {
		a.setSelectionLocked(snap.Instances[0].ConnectID)
	}
}

func (a *AppView) setSelectionLocked(connectID string) {
	if a.selected == connectID {
		return
	}
	a.selected = connectID
	a.tab = tabOverview
	a.doctor = nil
	a.doctorFor = ""
	a.doctorErr = ""
	a.closeLogLocked()
}

func (a *AppView) selectedInstance(snap model.Snapshot) (model.InstanceStatus, bool) {
	for _, inst := range snap.Instances {
		if inst.ConnectID == a.selected {
			return inst, true
		}
	}
	return model.InstanceStatus{}, false
}

// startAction must be called while mu is held, from a frame callback. work runs
// in a goroutine; done runs afterwards with mu held.
func (a *AppView) startAction(c *ui.Context, key string, work func() error, done func(error)) {
	if a.busy[key] {
		return
	}
	a.busy[key] = true
	c.Invalidate()
	go func() {
		err := work()
		a.mu.Lock()
		a.busy[key] = false
		if done != nil {
			done(err)
		} else if err != nil {
			a.setToastLocked("error", err.Error())
		}
		a.mu.Unlock()
		c.Invalidate()
	}()
}

func (a *AppView) setToastLocked(kind, message string) {
	a.toast.seq++
	a.toast.kind = kind
	a.toast.message = message
}

func (a *AppView) toasts(c *ui.Context) {
	if a.toast.seq != a.shownToast && a.toast.message != "" {
		a.shownToast = a.toast.seq
		feedback.ShowToast(c, feedback.ToastProps{
			ID:      "inferlink-desktop-notify",
			Title:   a.toast.message,
			Type:    toastType(a.toast.kind),
			Timeout: 6 * time.Second,
		})
	}
	feedback.ToastHost(c, feedback.ToastHostProps{Placement: feedback.ToastBottomRight})
}

func toastType(kind string) feedback.ToastType {
	switch kind {
	case "success":
		return feedback.ToastSuccess
	case "warning":
		return feedback.ToastWarning
	case "error":
		return feedback.ToastError
	case "info":
		return feedback.ToastInfo
	case "loading":
		return feedback.ToastLoading
	default:
		return feedback.ToastDefault
	}
}

func (a *AppView) copyLocked(c *ui.Context, text, success string) {
	if text == "" {
		return
	}
	a.startAction(c, "copy", func() error { return a.ctrl.CopyText(text) }, func(err error) {
		if err != nil {
			a.setToastLocked("error", "复制失败："+err.Error())
			return
		}
		a.setToastLocked("success", success)
	})
}

func (a *AppView) openMainWindow(c *ui.Context, connectID string) {
	go func() {
		a.ctrl.OpenMainWindow(connectID)
		c.Invalidate()
	}()
}

func (a *AppView) quitDesktop(c *ui.Context) {
	go func() {
		a.ctrl.QuitDesktop()
		c.Invalidate()
	}()
}

func (a *AppView) stateKey(kind string, connectID string) string {
	return fmt.Sprintf("%s:%s", kind, connectID)
}
