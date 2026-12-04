package dialog

import (
	"testing"

	"github.com/jing2uo/cellar/internal/reconcile"
)

func TestRowText(t *testing.T) {
	for _, c := range []struct {
		rt   rowText
		want string
	}{
		{rowText{detail: "wineboot -i (wine-11.0)"}, "wineboot -i (wine-11.0)"},
		{rowText{detail: "winetricks vcrun2022", done: 1, total: 3}, "2/3  winetricks vcrun2022"},
		{rowText{done: 0, total: 2}, "1/2"},
		{rowText{done: 2, total: 2}, "2/2"},
		// Bytes, for a download: a percentage.
		{rowText{detail: "wine-11.0.tar.xz", done: 50 << 20, total: 200 << 20}, "25%  wine-11.0.tar.xz"},
	} {
		if got := c.rt.line(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.rt, got, c.want)
		}
	}
}

func TestWords(t *testing.T) {
	zh, en := words(true, "记事本"), words(false, "Notepad++")
	if zh.title != "正在准备 记事本" || en.title != "Preparing Notepad++" {
		t.Errorf("titles %q %q", zh.title, en.title)
	}
	for _, id := range []reconcile.StageID{reconcile.StageRunner, reconcile.StageWine, reconcile.StageConfig, reconcile.StageDeps, reconcile.StageInstall} {
		if zh.stage(id) == string(id) || en.stage(id) == string(id) {
			t.Errorf("no words for %s", id)
		}
	}
	if zh.stage("later") != "later" {
		t.Error("an unknown stage goes by its id")
	}
	deps := reconcile.Event{Stage: reconcile.StageDeps, Kind: reconcile.EventFail, Reason: "failed: a b", Failed: []string{"a", "b"}}
	if got := zh.failed(deps); got != "失败：a b（下次启动重试）" {
		t.Errorf("zh deps: %q", got)
	}
	fatal := reconcile.Event{Kind: reconcile.EventFail, Reason: "wineboot -i: exit status 1\nlots\nof output"}
	if got := en.failed(fatal); got != "wineboot -i: exit status 1" {
		t.Errorf("fatal: %q", got)
	}
	if got := zh.reason(reconcile.ReasonDepsFailed); got != "依赖失败，下次启动重试" {
		t.Errorf("zh skip: %q", got)
	}
	if got := en.reason(reconcile.ReasonDepsFailed); got != reconcile.ReasonDepsFailed {
		t.Errorf("en skip: %q", got)
	}
}

// With no display, Open fails (the helper cannot open a window), and does
// not hang; a build without the helper says so.
func TestOpenNoDisplay(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	d, err := Open("x")
	if err == nil {
		d.Close()
		t.Fatal("opened with no display")
	}
	t.Log(err)
}
