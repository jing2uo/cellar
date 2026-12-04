package dialog

import (
	"strings"

	"github.com/jing2uo/cellar/internal/reconcile"
)

// text is the window's wording, in its language.
type text struct {
	zh                                                                      bool
	title, note, failNote, notice, waiting, cancel, canceling, close, rerun string
	stages                                                                  map[reconcile.StageID]string
}

func words(zh bool, app string) text {
	if zh {
		return text{
			zh:        true,
			title:     "正在准备 " + app,
			note:      "这可能需要几分钟，完成后应用会自动打开。",
			failNote:  "准备没有完成，应用没有打开。",
			notice:    "正在为首次运行做准备，可能需要几分钟，完成后应用会自动打开。",
			waiting:   "等待另一个 Cellar 操作完成",
			cancel:    "取消",
			canceling: "正在取消…",
			close:     "关闭",
			rerun:     "在终端运行以下命令可查看完整输出：",
			stages: map[reconcile.StageID]string{
				reconcile.StageRunner:  "下载 Wine",
				reconcile.StageWine:    "准备 Wine 环境",
				reconcile.StageConfig:  "配置环境",
				reconcile.StageDeps:    "安装依赖",
				reconcile.StageInstall: "安装应用",
			},
		}
	}
	return text{
		title:     "Preparing " + app,
		note:      "This can take a few minutes. The app opens when it is done.",
		failNote:  "Setting up did not finish, and the app was not started.",
		notice:    "Getting ready to run; this can take a few minutes. The app opens when it is done.",
		waiting:   "Waiting for another Cellar operation to finish",
		cancel:    "Cancel",
		canceling: "Canceling…",
		close:     "Close",
		rerun:     "For the whole output, run this in a terminal:",
		stages: map[reconcile.StageID]string{
			reconcile.StageRunner:  "Download Wine",
			reconcile.StageWine:    "Prepare the Wine environment",
			reconcile.StageConfig:  "Configure the environment",
			reconcile.StageDeps:    "Install dependencies",
			reconcile.StageInstall: "Install the app",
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
		if t.zh {
			return "失败：" + strings.Join(e.Failed, " ") + "（下次启动重试）"
		}
		return "failed: " + strings.Join(e.Failed, " ") + " (retried on the next launch)"
	}
	return firstLine(e.Reason)
}

// reason words the reasons reconcile gives for a skip.
func (t text) reason(r string) string {
	if t.zh && r == reconcile.ReasonDepsFailed {
		return "依赖失败，下次启动重试"
	}
	return firstLine(r)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
