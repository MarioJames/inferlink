package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo"
)

const (
	// defaultOperationTimeout bounds every mutating CLI call and every upstream
	// service lifecycle call.
	defaultOperationTimeout = 30 * time.Second
	// defaultDoctorTimeout bounds doctor, which probes relay and upstream.
	defaultDoctorTimeout = 15 * time.Second
)

var errCLIUnavailable = errors.New("inferlink CLI 不可用")

// desktopMonitor is the part of monitor.Monitor the controller and tray need.
// Keeping it narrow lets controller tests drive refresh and snapshots without
// starting the real polling loops.
type desktopMonitor interface {
	Snapshot() model.Snapshot
	Refresh(check bool)
}

// desktopController implements model.Controller on top of the CLI process
// wrapper, the state monitor and the desktop-local upstream service manager.
type desktopController struct {
	client   model.CLIClient
	monitor  desktopMonitor
	upstream model.UpstreamManager

	// binaryErr is set when the inferlink binary could not be resolved. CLI
	// calls then fail with a useful message instead of "exec: no command",
	// while the monitor still reports the compatibility failure to the UI.
	binaryErr error

	operationTimeout time.Duration
	doctorTimeout    time.Duration

	// Callbacks are installed by the desktop shell before the monitor starts.
	clipboard func(text string)
	notify    func(kind, message string)
	openMain  func(connectID string)
	quit      func()
}

var _ model.Controller = (*desktopController)(nil)

func newDesktopController(client model.CLIClient, mon desktopMonitor, upstream model.UpstreamManager) *desktopController {
	return &desktopController{
		client:           client,
		monitor:          mon,
		upstream:         upstream,
		operationTimeout: defaultOperationTimeout,
		doctorTimeout:    defaultDoctorTimeout,
	}
}

func (c *desktopController) Snapshot() model.Snapshot {
	if c == nil || c.monitor == nil {
		return model.Snapshot{}
	}
	return c.monitor.Snapshot()
}

func (c *desktopController) Refresh(check bool) {
	if c == nil || c.monitor == nil {
		return
	}
	c.monitor.Refresh(check)
}

func (c *desktopController) operationContext() (context.Context, context.CancelFunc) {
	timeout := c.operationTimeout
	if timeout <= 0 {
		timeout = defaultOperationTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (c *desktopController) doctorContext() (context.Context, context.CancelFunc) {
	timeout := c.doctorTimeout
	if timeout <= 0 {
		timeout = defaultDoctorTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

func (c *desktopController) cliReady() error {
	if c == nil || c.client == nil {
		return errCLIUnavailable
	}
	if c.binaryErr != nil {
		return c.binaryErr
	}
	return nil
}

func (c *desktopController) refreshAfterOperation() {
	if c == nil || c.monitor == nil {
		return
	}
	c.monitor.Refresh(true)
}

func (c *desktopController) notifyNonFatal(kind, message string) {
	if c == nil || c.notify == nil || message == "" {
		return
	}
	c.notify(kind, message)
}

// Connect pairs a tunnel. When autostart was requested the systemd user unit is
// installed only after pairing succeeds; a unit installation failure is
// reported as a toast because the tunnel itself is already usable.
func (c *desktopController) Connect(req model.ConnectRequest) (model.ConnectResult, error) {
	var result model.ConnectResult
	if err := c.cliReady(); err != nil {
		return result, err
	}

	ctx, cancel := c.operationContext()
	result, err := c.client.Connect(ctx, req)
	cancel()
	if err != nil {
		c.refreshAfterOperation()
		return result, err
	}

	if req.EnableAutostart && result.ConnectID != "" {
		installCtx, installCancel := c.operationContext()
		_, installErr := c.client.Install(installCtx, result.ConnectID)
		installCancel()
		if installErr != nil {
			label := result.Name
			if label == "" {
				label = result.ConnectID
			}
			c.notifyNonFatal("warning", fmt.Sprintf("隧道 %s 已连接，但开机自启设置失败：%v", label, installErr))
		}
	}

	c.refreshAfterOperation()
	return result, nil
}

func (c *desktopController) StartTunnel(target string, all bool) error {
	if err := c.cliReady(); err != nil {
		return err
	}
	ctx, cancel := c.operationContext()
	_, err := c.client.Start(ctx, target, all)
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) StopTunnel(target string, all bool) error {
	if err := c.cliReady(); err != nil {
		return err
	}
	ctx, cancel := c.operationContext()
	_, err := c.client.Stop(ctx, target, all)
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) RestartTunnel(target string, all bool) error {
	if err := c.cliReady(); err != nil {
		return err
	}
	ctx, cancel := c.operationContext()
	_, err := c.client.Restart(ctx, target, all)
	cancel()
	c.refreshAfterOperation()
	return err
}

// SetAutostart installs or removes the systemd user unit; it never touches the
// tunnel's pairing state.
func (c *desktopController) SetAutostart(target string, enabled bool) error {
	if err := c.cliReady(); err != nil {
		return err
	}
	ctx, cancel := c.operationContext()
	var err error
	if enabled {
		_, err = c.client.Install(ctx, target)
	} else {
		_, err = c.client.Uninstall(ctx, target, false, false)
	}
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) RemoveTunnel(target string, localOnly bool) (model.RemoveResult, error) {
	if err := c.cliReady(); err != nil {
		return model.RemoveResult{}, err
	}
	ctx, cancel := c.operationContext()
	result, err := c.client.Remove(ctx, target, localOnly)
	cancel()
	c.refreshAfterOperation()
	return result, err
}

func (c *desktopController) RunDoctor(target string) (model.DoctorReport, error) {
	if err := c.cliReady(); err != nil {
		return model.DoctorReport{}, err
	}
	ctx, cancel := c.doctorContext()
	defer cancel()
	return c.client.Doctor(ctx, target)
}

func (c *desktopController) OpenLogStream(ctx context.Context, target string, lines int) (model.LogStream, error) {
	if err := c.cliReady(); err != nil {
		return nil, err
	}
	return c.client.StreamLogs(ctx, target, lines)
}

func (c *desktopController) SaveUpstreamBinding(binding model.UpstreamBinding) error {
	if c == nil || c.upstream == nil {
		return errors.New("本地推理服务管理器不可用")
	}
	err := c.upstream.SaveBinding(binding)
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) DeleteUpstreamBinding(connectID string) error {
	if c == nil || c.upstream == nil {
		return errors.New("本地推理服务管理器不可用")
	}
	err := c.upstream.DeleteBinding(connectID)
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) StartUpstreamService(connectID string) error {
	if c == nil || c.upstream == nil {
		return errors.New("本地推理服务管理器不可用")
	}
	ctx, cancel := c.operationContext()
	err := c.upstream.Start(ctx, connectID)
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) StopUpstreamService(connectID string) error {
	if c == nil || c.upstream == nil {
		return errors.New("本地推理服务管理器不可用")
	}
	ctx, cancel := c.operationContext()
	err := c.upstream.Stop(ctx, connectID)
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) RestartUpstreamService(connectID string) error {
	if c == nil || c.upstream == nil {
		return errors.New("本地推理服务管理器不可用")
	}
	ctx, cancel := c.operationContext()
	err := c.upstream.Restart(ctx, connectID)
	cancel()
	c.refreshAfterOperation()
	return err
}

func (c *desktopController) CopyText(text string) error {
	if text == "" {
		return nil
	}
	if c.clipboard != nil {
		c.clipboard(text)
		return nil
	}
	mygo.Clipboard.WriteText(text)
	return nil
}

func (c *desktopController) OpenMainWindow(selectConnectID string) {
	if c == nil || c.openMain == nil {
		return
	}
	c.openMain(selectConnectID)
}

func (c *desktopController) QuitDesktop() {
	if c == nil || c.quit == nil {
		return
	}
	c.quit()
}
