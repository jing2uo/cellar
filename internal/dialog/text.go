package dialog

import (
	"strings"

	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/locales/cli"
)

// text is the window's wording, in one language.
type text struct {
	lang                                                                    string
	title, note, failNote, notice, waiting, cancel, canceling, close, rerun string
	stages                                                                  map[reconcile.StageID]string
}

func words(lang, app string) text {
	T := func(key string, args ...any) string { return cli.Text(lang, key, args...) }
	return text{
		lang:      lang,
		title:     T("Preparing {0}", app),
		note:      T("This can take a few minutes. The app opens when it is done."),
		failNote:  T("Setting up did not finish, and the app was not started."),
		notice:    T("Getting ready to run; this can take a few minutes. The app opens when it is done."),
		waiting:   T("Waiting for another Cellar operation to finish"),
		cancel:    T("Cancel"),
		canceling: T("Canceling…"),
		close:     T("Close"),
		rerun:     T("For the whole output, run this in a terminal:"),
		stages: map[reconcile.StageID]string{
			reconcile.StageRunner:  T("Download Wine"),
			reconcile.StageWine:    T("Prepare the Wine environment"),
			reconcile.StageConfig:  T("Configure the environment"),
			reconcile.StageDeps:    T("Install dependencies"),
			reconcile.StageInstall: T("Install the app"),
		},
	}
}

// stage names a stage; one this cellar has no words for (a newer
// reconcile's) by its id.
func (t text) stage(id reconcile.StageID) string {
	if s, ok := t.stages[id]; ok {
		return s
	}
	return string(id)
}

// failed is a failed stage's small print: the steps that failed, or the
// first line of the error.
func (t text) failed(e reconcile.Event) string {
	if len(e.Failed) > 0 {
		return cli.Text(t.lang, "failed: {0} (retried on the next launch)", strings.Join(e.Failed, " "))
	}
	return firstLine(e.Reason)
}

// reason words the reasons reconcile gives for a skip.
func (t text) reason(r string) string {
	if r == reconcile.ReasonDepsFailed {
		return cli.Text(t.lang, reconcile.ReasonDepsFailed)
	}
	return firstLine(r)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
