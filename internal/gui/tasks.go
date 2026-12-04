//go:build !nogui

package gui

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Long work (wineboot, winetricks downloads) runs as a task the page polls,
// so the window never blocks and the log is visible as it happens.
type Task struct {
	ID     string    `json:"id"`
	Prefix string    `json:"prefix"`
	Title  string    `json:"title"`
	Done   bool      `json:"done"`
	Error  string    `json:"error,omitempty"`
	Lines  []string  `json:"lines"`
	Start  time.Time `json:"start"`
	// Progress is the share done, 0 to 1, for a task that measures it;
	// -1 otherwise.
	Progress float64 `json:"progress"`
	// Cancelable: Cancel stops it.
	Cancelable bool `json:"cancelable"`
	Canceled   bool `json:"canceled,omitempty"`
}

type tasks struct {
	mu      sync.Mutex
	n       int
	byID    map[string]*Task
	cancels map[string]context.CancelFunc
}

func (t *tasks) start(prefix, title string, fn func(log func(string)) error) string {
	return t.startCtx(prefix, title, false, func(_ context.Context, log func(string), _ func(float64)) error {
		return fn(log)
	})
}

// startCtx runs a task that may report its progress and, when cancelable,
// stops when its context is.
func (t *tasks) startCtx(prefix, title string, cancelable bool, fn func(ctx context.Context, log func(string), progress func(float64)) error) string {
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	t.n++
	id := fmt.Sprintf("t%d", t.n)
	task := &Task{ID: id, Prefix: prefix, Title: title, Lines: []string{}, Start: time.Now(), Progress: -1, Cancelable: cancelable}
	if t.byID == nil {
		t.byID = map[string]*Task{}
		t.cancels = map[string]context.CancelFunc{}
	}
	t.byID[id] = task
	t.cancels[id] = cancel
	t.mu.Unlock()
	progress := func(p float64) {
		t.mu.Lock()
		task.Progress = p
		t.mu.Unlock()
	}
	go func() {
		defer cancel()
		err := fn(ctx, func(line string) {
			t.mu.Lock()
			task.Lines = append(task.Lines, line)
			if len(task.Lines) > 400 {
				task.Lines = task.Lines[len(task.Lines)-400:]
			}
			t.mu.Unlock()
		}, progress)
		t.mu.Lock()
		task.Done = true
		delete(t.cancels, id)
		switch {
		case ctx.Err() != nil && task.Canceled:
			task.Error = "canceled"
		case err != nil:
			task.Error = err.Error()
		}
		t.mu.Unlock()
	}()
	return id
}

// cancel stops a cancelable task that is still running.
func (t *tasks) cancel(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	task, ok := t.byID[id]
	if !ok || task.Done {
		return nil
	}
	if !task.Cancelable {
		return fmt.Errorf("task %s cannot be canceled", id)
	}
	task.Canceled = true
	t.cancels[id]()
	return nil
}

func (t *tasks) get(id string) (Task, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	task, ok := t.byID[id]
	if !ok {
		return Task{}, false
	}
	cp := *task
	cp.Lines = append([]string{}, task.Lines...)
	return cp, true
}

// running is the unfinished task of a prefix, if any: one at a time, since
// two applies or winetricks runs on one prefix would race.
func (t *tasks) running(prefix string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, task := range t.byID {
		if task.Prefix == prefix && !task.Done {
			return id
		}
	}
	return ""
}
