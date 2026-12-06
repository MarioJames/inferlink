package ui

import (
	"github.com/MarioJames/inferlink/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

func (a *AppView) overlays(c *ui.Context, snap model.Snapshot) {
	a.settingsModal(c, snap)
	a.connectDrawer(c)
	a.bindingDrawer(c)
	a.removeModal(c)
}
