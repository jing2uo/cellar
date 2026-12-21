package reconcile

import (
	"errors"
	"slices"
)

// StageID names a coarse part of an apply, as a progress display lists
// them. Apply's steps fall into these, in this order; a display shows a
// handful of lines a user can follow, not every registry value.
type StageID string

const (
	// StageWine: wineboot (the prefix made or updated, Gecko / Mono taken
	// up) and the add-on links.
	StageWine StageID = "wine"
	// StageConfig: the registry import, fonts copied or removed, drives.
	StageConfig StageID = "config"
	// StageDeps: the winetricks verbs.
	StageDeps StageID = "deps"
	// StageInstall: the vendor's installer.
	StageInstall StageID = "install"
	// StageRunner: the download of a followed runner of which nothing is
	// installed yet (runner = "soda"). Not Apply's: it comes before the
	// plan, which needs a Wine; a progress display shows it first.
	StageRunner StageID = "runner"
)

// stageOrder is the order the stages run, and are listed, in.
var stageOrder = []StageID{StageWine, StageConfig, StageDeps, StageInstall}

// Stage is one part of an apply that has work to do.
type Stage struct {
	ID StageID `json:"id"`
}

// EventKind is what an Event tells of its stage.
type EventKind string

const (
	EventStart    EventKind = "start"
	EventDetail   EventKind = "detail"   // Detail: the step under way, as Apply logs it
	EventProgress EventKind = "progress" // Done of Total
	EventDone     EventKind = "done"
	EventFail     EventKind = "fail" // Reason; Failed for a stage whose failed steps did not stop the apply
	EventSkip     EventKind = "skip" // Reason
)

// Event reports an apply's progress through its stages (Plan.OnEvent).
type Event struct {
	Stage  StageID   `json:"stage"`
	Kind   EventKind `json:"kind"`
	Detail string    `json:"detail,omitempty"`
	// Done and Total count units of the stage's work: winetricks verbs
	// for StageDeps; bytes, for a download.
	Done  int64 `json:"done,omitempty"`
	Total int64 `json:"total,omitempty"`
	// Reason is why a stage failed or was skipped: the error, for one that
	// stopped the apply.
	Reason string `json:"reason,omitempty"`
	// Failed names the steps of a stage that failed without stopping the
	// apply (StageDeps: its verbs). They are retried on the next apply.
	Failed []string `json:"failed,omitempty"`
}

// ReasonDepsFailed is why the installer was skipped: it may need what
// failed, so it waits for the next apply.
const ReasonDepsFailed = "dependencies failed; retried on the next launch"

// ErrCanceled: Plan.Canceled said to stop. Nothing was recorded, so the
// next plan has the steps not done again.
var ErrCanceled = errors.New("apply canceled")

// Stages lists the stages this plan has work in, in order. Deferred
// changes are not this apply's, and add nothing. The list stands for the
// whole apply: after wineboot Apply works out fonts and drives again, which
// may change how much a stage does, not which stages there are.
func (pl *Plan) Stages() []Stage {
	out := []Stage{}
	if len(pl.Changes) > 0 && pl.Changes[0].Op == "init" && pl.Changes[0].Deferred {
		return out // Apply does nothing
	}
	has := map[StageID]bool{}
	for _, c := range pl.Changes {
		if c.Deferred {
			continue
		}
		switch c.Op {
		case "init", "update", "addons", "prune":
			has[StageWine] = true
		case "set", "delete", "link", "unlink", "map", "unmap":
			has[StageConfig] = true
		}
	}
	if gecko, mono := addonsPending(pl.sets); gecko || mono {
		has[StageWine] = true
	}
	has[StageDeps] = len(pl.deps) > 0
	has[StageInstall] = pl.install != nil && !pl.install.Deferred
	for _, id := range stageOrder {
		if has[id] {
			out = append(out, Stage{ID: id})
		}
	}
	return out
}

// stager turns Apply's steps into Events. A stage ends when the next one
// listed begins, or, for the last, when Apply has finished: what Apply does
// after the installer (the fonts' registry, waiting for wineserver, the
// state) is part of the last stage. With no OnEvent, it does nothing.
type stager struct {
	emit   func(Event)
	stages []StageID
	cur    int  // index in stages of the stage under way; -1 before the first
	quiet  bool // cur was skipped, not started: no details for it
	end    *Event
}

func (pl *Plan) stager() *stager {
	s := &stager{cur: -1}
	if pl.OnEvent == nil {
		return s
	}
	s.emit = pl.OnEvent
	for _, st := range pl.Stages() {
		s.stages = append(s.stages, st.ID)
	}
	return s
}

// enter starts stage id, ending the one under way and any listed between.
// A stage not listed, or one already passed (the Gecko / Mono wineboot
// after the registry), starts nothing: its steps count in the current one.
func (s *stager) enter(id StageID) {
	if i := s.advance(id); i >= 0 {
		s.emit(Event{Stage: id, Kind: EventStart})
	}
}

// skip passes over stage id, which ends as skipped, for reason.
func (s *stager) skip(id StageID, reason string) {
	if s.advance(id) >= 0 {
		s.quiet = true
		s.end = &Event{Stage: id, Kind: EventSkip, Reason: reason}
	}
}

// advance moves to id if it is listed and ahead, and returns its index;
// -1 otherwise.
func (s *stager) advance(id StageID) int {
	if s.emit == nil {
		return -1
	}
	i := slices.Index(s.stages, id)
	if i <= s.cur {
		return -1
	}
	s.close()
	for j := s.cur + 1; j < i; j++ {
		s.emit(Event{Stage: s.stages[j], Kind: EventDone}) // nothing left in it
	}
	s.cur, s.quiet, s.end = i, false, nil
	return i
}

// close ends the stage under way: done, unless it failed or was skipped.
func (s *stager) close() {
	if s.cur < 0 {
		return
	}
	e := Event{Stage: s.stages[s.cur], Kind: EventDone}
	if s.end != nil {
		e = *s.end
	}
	s.emit(e)
}

func (s *stager) detail(text string) {
	if s.emit != nil && s.cur >= 0 && !s.quiet {
		s.emit(Event{Stage: s.stages[s.cur], Kind: EventDetail, Detail: text})
	}
}

func (s *stager) progress(done, total int64) {
	if s.emit != nil && s.cur >= 0 && !s.quiet {
		s.emit(Event{Stage: s.stages[s.cur], Kind: EventProgress, Done: done, Total: total})
	}
}

// failed marks the stage under way as failed, once it ends, by steps the
// apply went past.
func (s *stager) failed(reason string, steps []string) {
	if s.emit != nil && s.cur >= 0 {
		s.end = &Event{Stage: s.stages[s.cur], Kind: EventFail, Reason: reason, Failed: steps}
	}
}

// finish ends the apply's stages for what Apply returned. A failure that
// stopped it fails the stage under way (the first, before any began) and
// leaves the rest as they are; ErrBusy and ErrCanceled tell nothing: there
// is nothing to show for the one, nobody to show it to for the other.
func (s *stager) finish(err error) {
	if s.emit == nil || len(s.stages) == 0 || errors.Is(err, ErrBusy) || errors.Is(err, ErrCanceled) {
		return
	}
	var partial *PartialError
	if err != nil && !errors.As(err, &partial) {
		i := max(s.cur, 0)
		s.emit(Event{Stage: s.stages[i], Kind: EventFail, Reason: err.Error()})
		return
	}
	s.close()
	for j := s.cur + 1; j < len(s.stages); j++ {
		s.emit(Event{Stage: s.stages[j], Kind: EventDone})
	}
}
