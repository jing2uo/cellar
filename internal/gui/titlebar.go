//go:build !nogui

package gui

/*
#cgo pkg-config: gtk4
#include <gtk/gtk.h>

static void plain_titlebar(void *w) {
	GtkWidget *bar = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
	gtk_widget_set_visible(bar, FALSE);
	gtk_window_set_titlebar(GTK_WINDOW(w), bar);
}
*/
import "C"

import "github.com/wailsapp/wails/v3/pkg/application"

// plainTitlebar takes GTK's title bar off the window: the page's own top
// rows (the sidebar's brand row and the bar over the content) drag it,
// and the page draws the close button. A hidden widget as the titlebar,
// not a frameless window, so the window keeps its client-side shadow,
// rounded corners and resize edges. The way Parkland does it
// (github.com/flatpark/parkland, titlebar.go), after Magpie's
// (github.com/yetone/magpie, internal/gui/titlebar_gtk4.go, MIT).
func plainTitlebar(w *application.WebviewWindow) {
	application.InvokeSync(func() {
		if p := w.NativeWindow(); p != nil {
			C.plain_titlebar(p)
		}
	})
}
