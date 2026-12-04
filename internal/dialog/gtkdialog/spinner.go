//go:build linux

package main

import (
	"math"
	"os"
	"time"

	"github.com/ebitengine/purego"
)

// GtkSpinner draws the icon process-working-symbolic, which GdkPixbuf
// loads. In the Freedesktop 26.08 and GNOME 51 runtimes GdkPixbuf hands
// that to glycin, whose sandboxed loaders do not run everywhere a Flatpak
// app does (not under `flatpak run` of the bare runtime, at least): the
// spinner then draws nothing, and a running stage looks like no stage at
// all. So the icon is tried once; failing, the spinner is drawn here with
// cairo, which needs no loader: a ring of dashes fading round, in the
// theme's text color.
var (
	gtkIconThemeGetDefault func() uintptr
	gtkIconThemeLoadIcon   func(theme uintptr, name string, size int32, flags int32, err uintptr) uintptr
	gObjectUnref           func(obj uintptr)
	gTimeoutAdd            func(ms uint32, fn, data uintptr) uint32
	gtkDrawingAreaNew      func() uintptr
	gtkWidgetQueueDraw     func(w uintptr)
	gtkWidgetGetAllocW     func(w uintptr) int32
	gtkWidgetGetAllocH     func(w uintptr) int32
	gtkStyleCtxGetState    func(ctx uintptr) int32
	gtkStyleCtxGetColor    func(ctx uintptr, state int32, rgba *[4]float64)
	cairoSetSourceRGBA     func(cr uintptr, r, g, b, a float64)
	cairoSetLineWidth      func(cr uintptr, w float64)
	cairoSetLineCap        func(cr uintptr, cap int32)
	cairoArc               func(cr uintptr, xc, yc, radius, a1, a2 float64)
	cairoStroke            func(cr uintptr)
)

var spinnerFuncs = []struct {
	ptr  any
	name string
}{
	{&gtkIconThemeGetDefault, "gtk_icon_theme_get_default"},
	{&gtkIconThemeLoadIcon, "gtk_icon_theme_load_icon"},
	{&gObjectUnref, "g_object_unref"},
	{&gTimeoutAdd, "g_timeout_add"},
	{&gtkDrawingAreaNew, "gtk_drawing_area_new"},
	{&gtkWidgetQueueDraw, "gtk_widget_queue_draw"},
	{&gtkWidgetGetAllocW, "gtk_widget_get_allocated_width"},
	{&gtkWidgetGetAllocH, "gtk_widget_get_allocated_height"},
	{&gtkStyleCtxGetState, "gtk_style_context_get_state"},
	{&gtkStyleCtxGetColor, "gtk_style_context_get_color"},
	{&cairoSetSourceRGBA, "cairo_set_source_rgba"},
	{&cairoSetLineWidth, "cairo_set_line_width"},
	{&cairoSetLineCap, "cairo_set_line_cap"},
	{&cairoArc, "cairo_arc"},
	{&cairoStroke, "cairo_stroke"},
}

const cairoLineCapRound = 1

// spinners makes the rows' spinners: GTK's, or drawn ones.
type spinners struct {
	gtk   bool
	drawn map[uintptr]bool // drawn spinners, true while turning
	draw  uintptr          // their draw handler
}

func newSpinners() *spinners {
	s := &spinners{drawn: map[uintptr]bool{}}
	if pb := gtkIconThemeLoadIcon(gtkIconThemeGetDefault(), "process-working-symbolic", 16, 0, 0); pb != 0 {
		gObjectUnref(pb)
		s.gtk = os.Getenv("CELLAR_DIALOG_SPINNER") != "drawn" // for a look at the other
	}
	if s.gtk {
		return s
	}
	start := time.Now()
	s.draw = purego.NewCallback(func(w, cr, _ uintptr) uintptr {
		var fg [4]float64
		ctx := gtkWidgetGetStyleCtx(w)
		gtkStyleCtxGetColor(ctx, gtkStyleCtxGetState(ctx), &fg)
		width, height := float64(gtkWidgetGetAllocW(w)), float64(gtkWidgetGetAllocH(w))
		size := math.Min(math.Min(width, height), 16)
		cx, cy, r := width/2, height/2, size/2-size/8
		cairoSetLineWidth(cr, size/8)
		cairoSetLineCap(cr, cairoLineCapRound)
		// One turn a second, in 12 steps, as GTK's own turns.
		const n = 12
		step := int(time.Since(start).Seconds()*n) % n
		for i := 0; i < n; i++ {
			// The dash at step is the head; those behind it fade.
			age := (step - i + n) % n
			alpha := fg[3] * (1 - float64(age)/n*0.85)
			a := float64(i)*2*math.Pi/n - math.Pi/2
			cairoSetSourceRGBA(cr, fg[0], fg[1], fg[2], alpha)
			cairoArc(cr, cx, cy, r, a-0.12, a+0.12)
			cairoStroke(cr)
		}
		return 0
	})
	gTimeoutAdd(1000/12, purego.NewCallback(func(_ uintptr) uintptr {
		for w, on := range s.drawn {
			if on {
				gtkWidgetQueueDraw(w)
			}
		}
		return 1 // G_SOURCE_CONTINUE
	}), 0)
	return s
}

// make returns a new spinner, turning.
func (s *spinners) make() uintptr {
	if s.gtk {
		sp := gtkSpinnerNew()
		gtkSpinnerStart(sp)
		return sp
	}
	w := gtkDrawingAreaNew()
	gtkWidgetSetSizeReq(w, 16, 16)
	gSignalConnectData(w, "draw", s.draw, 0, 0, 0)
	s.drawn[w] = false
	return w
}

// turning: whether w is the one shown, so the timer redraws only those.
func (s *spinners) turning(w uintptr, on bool) {
	if _, ok := s.drawn[w]; ok {
		s.drawn[w] = on
	}
}

// forget drops w, destroyed with its row.
func (s *spinners) forget(w uintptr) { delete(s.drawn, w) }
