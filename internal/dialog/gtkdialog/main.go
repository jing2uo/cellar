//go:build linux

// Command gtkdialog is cellar's progress window: a GTK 3 window drawn as
// cellar tells it on stdin (package proto).
//
// It is a program of its own, embedded in cellar (package dialog), for
// two reasons. GTK is loaded at run time with purego, without cgo, but a
// binary that can dlopen has to be dynamically linked, and cellar's
// launcher build is static so that it runs on any distribution. And the
// GUI build links GTK 4, which GTK 3 cannot share a process with.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"

	"github.com/jing2uo/cellar/internal/dialog/proto"
)

// GTK runs on the thread it was initialized on, the main one.
func init() { runtime.LockOSThread() }

// GTK 3 and GLib, as the Freedesktop and GNOME runtimes ship them. gboolean
// is an int32.
var (
	gSetPrgname            func(string)
	gIdleAdd               func(fn, data uintptr) uint32
	gSignalConnectData     func(obj uintptr, signal string, fn, data, destroy uintptr, flags int32) uint64
	gtkInitCheck           func(argc, argv uintptr) int32
	gtkMain                func()
	gtkMainQuit            func()
	gtkWindowNew           func(kind int32) uintptr
	gtkWindowSetTitle      func(w uintptr, title string)
	gtkWindowSetDefSize    func(w uintptr, width, height int32)
	gtkWindowSetPosition   func(w uintptr, pos int32)
	gtkWindowSetTypeHint   func(w uintptr, hint int32)
	gtkWindowSetIconName   func(w uintptr, name string)
	gtkWindowPresent       func(w uintptr)
	gtkContainerAdd        func(c, child uintptr)
	gtkContainerSetBorder  func(c uintptr, width uint32)
	gtkBoxNew              func(orientation, spacing int32) uintptr
	gtkBoxPackStart        func(box, child uintptr, expand, fill int32, padding uint32)
	gtkBoxPackEnd          func(box, child uintptr, expand, fill int32, padding uint32)
	gtkLabelNew            func(text string) uintptr
	gtkLabelSetText        func(l uintptr, text string)
	gtkLabelSetEllipsize   func(l uintptr, mode int32)
	gtkLabelSetMaxWidth    func(l uintptr, chars int32)
	gtkLabelSetLineWrap    func(l uintptr, wrap int32)
	gtkLabelSetSelectable  func(l uintptr, on int32)
	gtkLabelSetXalign      func(l uintptr, x float32)
	gtkSpinnerNew          func() uintptr
	gtkSpinnerStart        func(s uintptr)
	gtkStackNew            func() uintptr
	gtkStackAddNamed       func(s, child uintptr, name string)
	gtkStackSetVisibleName func(s uintptr, name string)
	gtkButtonNewWithLabel  func(label string) uintptr
	gtkButtonSetLabel      func(b uintptr, label string)
	gtkScrolledNew         func(h, v uintptr) uintptr
	gtkScrolledSetPolicy   func(s uintptr, h, v int32)
	gtkScrolledSetMaxH     func(s uintptr, height int32)
	gtkScrolledSetMinH     func(s uintptr, height int32)
	gtkScrolledPropagateH  func(s uintptr, on int32)
	gtkWidgetShowAll       func(w uintptr)
	gtkWidgetShow          func(w uintptr)
	gtkWidgetDestroy       func(w uintptr)
	gtkWidgetSetNoShowAll  func(w uintptr, on int32)
	gtkWidgetSetSensitive  func(w uintptr, on int32)
	gtkWidgetSetHalign     func(w uintptr, align int32)
	gtkWidgetSetValign     func(w uintptr, align int32)
	gtkWidgetSetHexpand    func(w uintptr, on int32)
	gtkWidgetSetSizeReq    func(w uintptr, width, height int32)
	gtkWidgetSetTooltip    func(w uintptr, text string)
	gtkWidgetGetStyleCtx   func(w uintptr) uintptr
	gtkStyleCtxAddClass    func(c uintptr, class string)
	gtkStyleCtxRemoveClass func(c uintptr, class string)
	gtkCSSProviderNew      func() uintptr
	gtkCSSProviderLoad     func(p uintptr, data string, length int, err uintptr) int32
	gdkScreenGetDefault    func() uintptr
	gtkStyleCtxAddScreen   func(screen, provider uintptr, priority uint32)
)

// GTK's enum values used here.
const (
	windowToplevel      = 0
	winPosCenter        = 1
	typeHintDialog      = 1
	orientHorizontal    = 0
	orientVertical      = 1
	ellipsizeEnd        = 3
	alignStart          = 1
	policyNever         = 2
	policyAutomatic     = 1
	priorityApplication = 600
)

func load() error {
	h, err := purego.Dlopen("libgtk-3.so.0", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	// GLib, GObject and GDK come in with GTK; dlsym on its handle finds
	// their symbols too.
	fns := []struct {
		ptr  any
		name string
	}{
		{&gSetPrgname, "g_set_prgname"},
		{&gIdleAdd, "g_idle_add"},
		{&gSignalConnectData, "g_signal_connect_data"},
		{&gtkInitCheck, "gtk_init_check"},
		{&gtkMain, "gtk_main"},
		{&gtkMainQuit, "gtk_main_quit"},
		{&gtkWindowNew, "gtk_window_new"},
		{&gtkWindowSetTitle, "gtk_window_set_title"},
		{&gtkWindowSetDefSize, "gtk_window_set_default_size"},
		{&gtkWindowSetPosition, "gtk_window_set_position"},
		{&gtkWindowSetTypeHint, "gtk_window_set_type_hint"},
		{&gtkWindowSetIconName, "gtk_window_set_icon_name"},
		{&gtkWindowPresent, "gtk_window_present"},
		{&gtkContainerAdd, "gtk_container_add"},
		{&gtkContainerSetBorder, "gtk_container_set_border_width"},
		{&gtkBoxNew, "gtk_box_new"},
		{&gtkBoxPackStart, "gtk_box_pack_start"},
		{&gtkBoxPackEnd, "gtk_box_pack_end"},
		{&gtkLabelNew, "gtk_label_new"},
		{&gtkLabelSetText, "gtk_label_set_text"},
		{&gtkLabelSetEllipsize, "gtk_label_set_ellipsize"},
		{&gtkLabelSetMaxWidth, "gtk_label_set_max_width_chars"},
		{&gtkLabelSetLineWrap, "gtk_label_set_line_wrap"},
		{&gtkLabelSetSelectable, "gtk_label_set_selectable"},
		{&gtkLabelSetXalign, "gtk_label_set_xalign"},
		{&gtkSpinnerNew, "gtk_spinner_new"},
		{&gtkSpinnerStart, "gtk_spinner_start"},
		{&gtkStackNew, "gtk_stack_new"},
		{&gtkStackAddNamed, "gtk_stack_add_named"},
		{&gtkStackSetVisibleName, "gtk_stack_set_visible_child_name"},
		{&gtkButtonNewWithLabel, "gtk_button_new_with_label"},
		{&gtkButtonSetLabel, "gtk_button_set_label"},
		{&gtkScrolledNew, "gtk_scrolled_window_new"},
		{&gtkScrolledSetPolicy, "gtk_scrolled_window_set_policy"},
		{&gtkScrolledSetMaxH, "gtk_scrolled_window_set_max_content_height"},
		{&gtkScrolledSetMinH, "gtk_scrolled_window_set_min_content_height"},
		{&gtkScrolledPropagateH, "gtk_scrolled_window_set_propagate_natural_height"},
		{&gtkWidgetShowAll, "gtk_widget_show_all"},
		{&gtkWidgetShow, "gtk_widget_show"},
		{&gtkWidgetDestroy, "gtk_widget_destroy"},
		{&gtkWidgetSetNoShowAll, "gtk_widget_set_no_show_all"},
		{&gtkWidgetSetSensitive, "gtk_widget_set_sensitive"},
		{&gtkWidgetSetHalign, "gtk_widget_set_halign"},
		{&gtkWidgetSetValign, "gtk_widget_set_valign"},
		{&gtkWidgetSetHexpand, "gtk_widget_set_hexpand"},
		{&gtkWidgetSetSizeReq, "gtk_widget_set_size_request"},
		{&gtkWidgetSetTooltip, "gtk_widget_set_tooltip_text"},
		{&gtkWidgetGetStyleCtx, "gtk_widget_get_style_context"},
		{&gtkStyleCtxAddClass, "gtk_style_context_add_class"},
		{&gtkStyleCtxRemoveClass, "gtk_style_context_remove_class"},
		{&gtkCSSProviderNew, "gtk_css_provider_new"},
		{&gtkCSSProviderLoad, "gtk_css_provider_load_from_data"},
		{&gdkScreenGetDefault, "gdk_screen_get_default"},
		{&gtkStyleCtxAddScreen, "gtk_style_context_add_provider_for_screen"},
	}
	for _, f := range append(fns, spinnerFuncs...) {
		if _, err := purego.Dlsym(h, f.name); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		purego.RegisterLibFunc(f.ptr, h, f.name)
	}
	return nil
}

// css: the states' marks in color, the details small and dim.
const css = `
.cellar-heading { font-weight: bold; font-size: larger; }
.cellar-note, .cellar-detail { font-size: smaller; opacity: 0.65; }
.cellar-mark { font-weight: bold; }
.cellar-wait, .cellar-skip { opacity: 0.5; }
.cellar-ok { color: #26a269; }
.cellar-fail { color: #c01c28; }
.cellar-pending { opacity: 0.6; }
.cellar-error { font-family: monospace; font-size: smaller; }
`

func addClass(w uintptr, classes ...string) {
	ctx := gtkWidgetGetStyleCtx(w)
	for _, c := range classes {
		gtkStyleCtxAddClass(ctx, c)
	}
}

func removeClass(w uintptr, classes ...string) {
	ctx := gtkWidgetGetStyleCtx(w)
	for _, c := range classes {
		gtkStyleCtxRemoveClass(ctx, c)
	}
}

func boolArg(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

type row struct {
	box, stack, mark, spinner, name, detail uintptr
	state, text                             string
}

// ui is the window; touched on the GTK thread only.
type ui struct {
	win, heading, note, rowsBox, footer, footerScroll, button uintptr
	rows                                                      map[string]*row
	spinners                                                  *spinners
	order                                                     []string
	action                                                    string
	shown                                                     bool
}

func newUI() *ui {
	u := &ui{rows: map[string]*row{}, spinners: newSpinners()}
	u.win = gtkWindowNew(windowToplevel)
	gtkWindowSetDefSize(u.win, 440, -1)
	gtkWindowSetPosition(u.win, winPosCenter)
	gtkWindowSetTypeHint(u.win, typeHintDialog)
	if id := os.Getenv("FLATPAK_ID"); id != "" {
		gtkWindowSetIconName(u.win, id)
	}
	gtkContainerSetBorder(u.win, 18)

	outer := gtkBoxNew(orientVertical, 14)
	gtkContainerAdd(u.win, outer)

	head := gtkBoxNew(orientVertical, 2)
	u.heading = label("", "cellar-heading")
	u.note = label("", "cellar-note")
	gtkLabelSetLineWrap(u.note, 1)
	gtkLabelSetMaxWidth(u.note, 50)
	gtkBoxPackStart(head, u.heading, 0, 0, 0)
	gtkBoxPackStart(head, u.note, 0, 0, 0)
	gtkBoxPackStart(outer, head, 0, 0, 0)

	u.rowsBox = gtkBoxNew(orientVertical, 10)
	gtkBoxPackStart(outer, u.rowsBox, 0, 0, 0)

	// The error, when there is one: selectable for a bug report, scrolled
	// when it is long (wineboot's output comes with it).
	u.footer = label("", "cellar-error")
	gtkLabelSetLineWrap(u.footer, 1)
	gtkLabelSetSelectable(u.footer, 1)
	gtkLabelSetMaxWidth(u.footer, 60)
	u.footerScroll = gtkScrolledNew(0, 0)
	gtkScrolledSetPolicy(u.footerScroll, policyNever, policyAutomatic)
	// A window already shown grows to what its content needs at least,
	// not to what it would like: the error gets room to be read.
	gtkScrolledSetMinH(u.footerScroll, 120)
	gtkScrolledSetMaxH(u.footerScroll, 220)
	gtkScrolledPropagateH(u.footerScroll, 1)
	gtkContainerAdd(u.footerScroll, u.footer)
	gtkWidgetSetNoShowAll(u.footerScroll, 1)
	gtkBoxPackStart(outer, u.footerScroll, 1, 1, 0)

	bar := gtkBoxNew(orientHorizontal, 0)
	u.button = gtkButtonNewWithLabel("")
	gtkBoxPackEnd(bar, u.button, 0, 0, 0)
	gtkBoxPackStart(outer, bar, 0, 0, 0)

	gSignalConnectData(u.button, "clicked", purego.NewCallback(func(_, _ uintptr) uintptr {
		u.press()
		return 0
	}), 0, 0, 0)
	// Closing the window is pressing the button: the user's way out
	// either way. The window stays until cellar says to go.
	gSignalConnectData(u.win, "delete-event", purego.NewCallback(func(_, _, _ uintptr) uintptr {
		u.press()
		return 1
	}), 0, 0, 0)
	return u
}

func label(text string, classes ...string) uintptr {
	l := gtkLabelNew(text)
	gtkWidgetSetHalign(l, alignStart)
	gtkLabelSetXalign(l, 0)
	addClass(l, classes...)
	return l
}

// press answers the button's action. Close ends the helper; Cancel waits
// for cellar, which ends what runs and then says quit.
func (u *ui) press() {
	if u.action == "" {
		return
	}
	fmt.Println(u.action)
	if u.action == proto.Close {
		gtkMainQuit()
	}
	u.action = "" // once
}

func (u *ui) setRows(rows []proto.Row) {
	for _, id := range u.order {
		u.spinners.forget(u.rows[id].spinner)
		gtkWidgetDestroy(u.rows[id].box)
	}
	u.rows, u.order = map[string]*row{}, nil
	for _, r := range rows {
		x := &row{}
		x.box = gtkBoxNew(orientHorizontal, 10)
		// The mark's place: a fixed square, the spinner or a sign.
		x.stack = gtkStackNew()
		gtkWidgetSetSizeReq(x.stack, 18, 18)
		gtkWidgetSetValign(x.stack, alignStart)
		x.mark = gtkLabelNew("")
		addClass(x.mark, "cellar-mark")
		x.spinner = u.spinners.make()
		gtkStackAddNamed(x.stack, x.mark, "mark")
		gtkStackAddNamed(x.stack, x.spinner, "spinner")
		gtkBoxPackStart(x.box, x.stack, 0, 0, 0)

		text := gtkBoxNew(orientVertical, 1)
		gtkWidgetSetHexpand(text, 1)
		x.name = label(r.Name)
		x.detail = label("", "cellar-detail")
		gtkLabelSetEllipsize(x.detail, ellipsizeEnd)
		gtkLabelSetMaxWidth(x.detail, 46)
		gtkBoxPackStart(text, x.name, 0, 0, 0)
		gtkBoxPackStart(text, x.detail, 0, 0, 0)
		gtkBoxPackStart(x.box, text, 1, 1, 0)

		gtkBoxPackStart(u.rowsBox, x.box, 0, 0, 0)
		u.rows[r.ID] = x
		u.order = append(u.order, r.ID)
		if u.shown {
			gtkWidgetShowAll(x.box)
		}
		u.setRow(r.ID, proto.Wait, "")
	}
}

var marks = map[string]string{proto.Wait: "·", proto.OK: "✓", proto.Fail: "✗", proto.Skip: "–"}

func (u *ui) setRow(id, state, detail string) {
	x := u.rows[id]
	if x == nil {
		return
	}
	removeClass(x.mark, "cellar-wait", "cellar-ok", "cellar-fail", "cellar-skip")
	removeClass(x.name, "cellar-pending")
	u.spinners.turning(x.spinner, state == proto.Run)
	if state == proto.Run {
		gtkStackSetVisibleName(x.stack, "spinner")
	} else {
		gtkLabelSetText(x.mark, marks[state])
		addClass(x.mark, "cellar-"+state)
		gtkStackSetVisibleName(x.stack, "mark")
	}
	if state == proto.Wait {
		addClass(x.name, "cellar-pending")
	}
	x.state, x.text = state, detail
	gtkLabelSetText(x.detail, detail)
	// Cut short on the line; whole in the tooltip.
	gtkWidgetSetTooltip(x.detail, detail)
}

func (u *ui) handle(m proto.Msg) {
	switch m.Op {
	case proto.OpSetup:
		gtkWindowSetTitle(u.win, m.Title)
		gtkLabelSetText(u.heading, m.Title)
		gtkLabelSetText(u.note, m.Note)
		gtkButtonSetLabel(u.button, m.Text)
		u.action = m.Action
		u.setRows(m.Rows)
	case proto.OpRows:
		u.setRows(m.Rows)
	case proto.OpRow:
		u.setRow(m.ID, m.State, m.Detail)
	case proto.OpFooter:
		if m.Note != "" {
			gtkLabelSetText(u.note, m.Note)
		}
		gtkLabelSetText(u.footer, m.Text)
		gtkWidgetShow(u.footer)
		gtkWidgetShow(u.footerScroll)
	case proto.OpButton:
		gtkButtonSetLabel(u.button, m.Text)
		gtkWidgetSetSensitive(u.button, boolArg(m.Enabled))
		u.action = ""
		if m.Enabled {
			u.action = m.Action
		}
	case proto.OpShow:
		if !u.shown {
			u.shown = true
			gtkWidgetShowAll(u.win)
			// A stack takes a hidden child as its visible one only once
			// shown: set the rows' marks again.
			for _, id := range u.order {
				x := u.rows[id]
				u.setRow(id, x.state, x.text)
			}
			gtkWindowPresent(u.win)
		}
	case proto.OpQuit:
		gtkMainQuit()
	}
}

// inbox hands messages from the stdin reader to the GTK thread: queued,
// then drained by an idle callback (g_idle_add may be called from any
// thread).
var (
	inboxMu sync.Mutex
	inbox   []proto.Msg
	drainCB uintptr
)

func post(m proto.Msg) {
	inboxMu.Lock()
	first := len(inbox) == 0
	inbox = append(inbox, m)
	inboxMu.Unlock()
	if first {
		gIdleAdd(drainCB, 0)
	}
}

func main() {
	if err := load(); err != nil {
		fmt.Fprintln(os.Stderr, "gtkdialog:", err)
		os.Exit(2)
	}
	// The window's app id on Wayland, its class on X11: the package's, so
	// the desktop shows its icon.
	if id := os.Getenv("FLATPAK_ID"); id != "" {
		gSetPrgname(id)
	} else {
		gSetPrgname("cellar")
	}
	if gtkInitCheck(0, 0) == 0 {
		fmt.Fprintln(os.Stderr, "gtkdialog: cannot open a display")
		os.Exit(3)
	}
	provider := gtkCSSProviderNew()
	gtkCSSProviderLoad(provider, css, -1, 0)
	gtkStyleCtxAddScreen(gdkScreenGetDefault(), provider, priorityApplication)

	u := newUI()
	drainCB = purego.NewCallback(func(_ uintptr) uintptr {
		inboxMu.Lock()
		ms := inbox
		inbox = nil
		inboxMu.Unlock()
		for _, m := range ms {
			u.handle(m)
		}
		return 0 // G_SOURCE_REMOVE: post adds it again
	})
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var m proto.Msg
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				fmt.Fprintln(os.Stderr, "gtkdialog:", err)
				continue
			}
			post(m)
		}
		// cellar is gone, or done with us: nobody to report to.
		post(proto.Msg{Op: proto.OpQuit})
	}()
	fmt.Println(proto.Ready)
	gtkMain()
}
