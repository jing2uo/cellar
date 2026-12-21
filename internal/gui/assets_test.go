//go:build !nogui

package gui

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/locales"
)

// The page and every locale file are served: i18n.js imports
// ./locales/<code>.js from the page's root.
func TestPage(t *testing.T) {
	page := Page()
	for _, name := range []string{"index.html", "i18n.js", "logo.svg"} {
		if _, err := fs.ReadFile(page, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, code := range locales.Codes()[1:] {
		data, err := fs.ReadFile(page, "locales/"+code+".js")
		if err != nil || !strings.Contains(string(data), "export const meta") {
			t.Errorf("locales/%s.js: %v", code, err)
		}
	}
	if _, err := fs.ReadFile(page, "locales/cli/zh.json"); err == nil {
		t.Error("locales/cli is not the page's")
	}
}
