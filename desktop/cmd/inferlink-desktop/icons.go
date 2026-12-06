package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"sync"

	"github.com/MarioJames/inferlink/desktop/internal/model"
)

// Icons are rendered at four times their final size and downsampled, which
// gives the tray a crisp 32x32 image on both standard and HiDPI bars while
// keeping the generator dependency-free (stdlib image/png only).
const (
	iconSize   = 32
	iconScale  = 4
	iconCanvas = iconSize * iconScale
)

var (
	iconMu       sync.Mutex
	iconCache    = map[model.HealthLevel][]byte{}
	appIconOnce  sync.Once
	appIconBytes []byte
)

// healthIcon returns the cached 32x32 PNG tray icon for level. Unknown levels
// use the neutral stopped icon so a new health state can never leave the tray
// without an image.
func healthIcon(level model.HealthLevel) []byte {
	iconMu.Lock()
	defer iconMu.Unlock()
	if data, ok := iconCache[level]; ok {
		return data
	}
	if !knownHealthLevel(level) {
		level = model.HealthStopped
		if data, ok := iconCache[level]; ok {
			return data
		}
	}
	data := renderHealthIcon(level)
	iconCache[level] = data
	return data
}

func knownHealthLevel(level model.HealthLevel) bool {
	switch level {
	case model.HealthHealthy, model.HealthUpstreamWarn, model.HealthTunnelError, model.HealthStopped:
		return true
	default:
		return false
	}
}

func healthColor(level model.HealthLevel) color.NRGBA {
	switch level {
	case model.HealthHealthy:
		return color.NRGBA{R: 0x22, G: 0xc5, B: 0x5e, A: 0xff}
	case model.HealthUpstreamWarn:
		return color.NRGBA{R: 0xf5, G: 0x9e, B: 0x0b, A: 0xff}
	case model.HealthTunnelError:
		return color.NRGBA{R: 0xef, G: 0x44, B: 0x44, A: 0xff}
	default:
		return color.NRGBA{R: 0x94, G: 0xa3, B: 0xb8, A: 0xff}
	}
}

func renderHealthIcon(level model.HealthLevel) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, iconCanvas, iconCanvas))
	base := healthColor(level)
	center := iconCanvas / 2
	fillCircle(img, center, center, 60, base)

	// A darker inner ring and a soft highlight give the dot some depth at
	// 32x32 without hiding the state color at its center.
	ring := color.NRGBA{
		R: uint8(int(base.R) * 78 / 100),
		G: uint8(int(base.G) * 78 / 100),
		B: uint8(int(base.B) * 78 / 100),
		A: 0xff,
	}
	strokeCircle(img, center, center, 51, 5, ring)
	highlight := color.NRGBA{
		R: uint8(int(base.R) + (255-int(base.R))*42/100),
		G: uint8(int(base.G) + (255-int(base.G))*42/100),
		B: uint8(int(base.B) + (255-int(base.B))*42/100),
		A: 0xff,
	}
	fillCircle(img, 48, 45, 10, highlight)

	return encodePNG(downsample(img))
}

// appWindowIcon returns the 32x32 PNG used for the main window's title bar and
// taskbar entry.
func appWindowIcon() []byte {
	appIconOnce.Do(func() {
		img := image.NewNRGBA(image.Rect(0, 0, iconCanvas, iconCanvas))
		indigo := color.NRGBA{R: 0x4f, G: 0x46, B: 0xe5, A: 0xff}
		white := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
		fillRoundRect(img, 5, 5, 123, 123, 30, indigo)
		strokeCircle(img, iconCanvas/2, iconCanvas/2, 36, 9, white)
		fillCircle(img, iconCanvas/2, iconCanvas/2, 10, white)
		appIconBytes = encodePNG(downsample(img))
	})
	return appIconBytes
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		// The encoder only fails on writer errors, and bytes.Buffer cannot.
		return nil
	}
	return buf.Bytes()
}

// downsample averages each iconScale x iconScale block with premultiplied
// alpha, so the transparent edge of a circle does not bleed a dark fringe.
func downsample(src *image.NRGBA) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, iconSize, iconSize))
	for y := 0; y < iconSize; y++ {
		for x := 0; x < iconSize; x++ {
			var r, g, b, a uint64
			for sy := 0; sy < iconScale; sy++ {
				for sx := 0; sx < iconScale; sx++ {
					pix := src.NRGBAAt(x*iconScale+sx, y*iconScale+sy)
					alpha := uint64(pix.A)
					r += uint64(pix.R) * alpha / 0xff
					g += uint64(pix.G) * alpha / 0xff
					b += uint64(pix.B) * alpha / 0xff
					a += alpha
				}
			}
			out := color.NRGBA{}
			if a > 0 {
				out.A = uint8(a / (iconScale * iconScale))
				// Recover straight alpha from the premultiplied block average.
				out.R = uint8(r * 0xff / a)
				out.G = uint8(g * 0xff / a)
				out.B = uint8(b * 0xff / a)
			}
			dst.SetNRGBA(x, y, out)
		}
	}
	return dst
}

func fillCircle(img *image.NRGBA, cx, cy, radius int, c color.NRGBA) {
	rr := radius * radius
	for y := cy - radius; y <= cy+radius; y++ {
		for x := cx - radius; x <= cx+radius; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= rr {
				setPixel(img, x, y, c)
			}
		}
	}
}

func strokeCircle(img *image.NRGBA, cx, cy, radius, width int, c color.NRGBA) {
	outer := radius + width/2
	inner := radius - width/2
	outerSq := outer * outer
	innerSq := inner * inner
	for y := cy - outer; y <= cy+outer; y++ {
		for x := cx - outer; x <= cx+outer; x++ {
			dx, dy := x-cx, y-cy
			d := dx*dx + dy*dy
			if d <= outerSq && d >= innerSq {
				setPixel(img, x, y, c)
			}
		}
	}
}

func fillRoundRect(img *image.NRGBA, x0, y0, x1, y1, radius int, c color.NRGBA) {
	if radius < 0 {
		radius = 0
	}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if !insideRoundRect(x, y, x0, y0, x1, y1, radius) {
				continue
			}
			setPixel(img, x, y, c)
		}
	}
}

func insideRoundRect(x, y, x0, y0, x1, y1, radius int) bool {
	cx := x
	if x < x0+radius {
		cx = x0 + radius
	} else if x > x1-radius {
		cx = x1 - radius
	}
	cy := y
	if y < y0+radius {
		cy = y0 + radius
	} else if y > y1-radius {
		cy = y1 - radius
	}
	dx, dy := x-cx, y-cy
	return dx*dx+dy*dy <= radius*radius
}

// drawThickLine fills a circle at every step along the segment, giving the
// glyphs rounded caps at the tray's final resolution.
func drawThickLine(img *image.NRGBA, x0, y0, x1, y1, width int, c color.NRGBA) {
	dx, dy := x1-x0, y1-y0
	steps := max(abs(dx), abs(dy))
	if steps == 0 {
		fillCircle(img, x0, y0, width/2, c)
		return
	}
	for i := 0; i <= steps; i++ {
		x := x0 + dx*i/steps
		y := y0 + dy*i/steps
		fillCircle(img, x, y, width/2, c)
	}
}

func setPixel(img *image.NRGBA, x, y int, c color.NRGBA) {
	if !(image.Point{X: x, Y: y}).In(img.Bounds()) {
		return
	}
	img.SetNRGBA(x, y, c)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
