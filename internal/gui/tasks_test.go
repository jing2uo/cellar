//go:build !nogui

package gui

import (
	"context"
	"errors"
	"testing"
	"time"
)

func waitDone(t *testing.T, ts *tasks, id string) Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		task, _ := ts.get(id)
		if task.Done {
			return task
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not end", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTaskProgressAndCancel(t *testing.T) {
	var ts tasks
	started := make(chan struct{})
	id := ts.startCtx("@runner", "x", true, func(ctx context.Context, log func(string), progress func(float64)) error {
		progress(0.25)
		log("downloading")
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	if task, _ := ts.get(id); task.Progress != 0.25 || !task.Cancelable || task.Done {
		t.Fatalf("running task: %+v", task)
	}
	if ts.running("@runner") != id {
		t.Error("running task not found by its key")
	}
	if err := ts.cancel(id); err != nil {
		t.Fatal(err)
	}
	if task := waitDone(t, &ts, id); task.Error != "canceled" || !task.Canceled {
		t.Errorf("canceled task: %+v", task)
	}
	if err := ts.cancel(id); err != nil {
		t.Errorf("cancel of a finished task: %v", err)
	}

	// A plain task: no progress, cannot be canceled; its error is kept.
	block := make(chan struct{})
	id = ts.start("p", "y", func(log func(string)) error { <-block; return errors.New("boom") })
	if task, _ := ts.get(id); task.Progress != -1 || task.Cancelable {
		t.Errorf("plain task: %+v", task)
	}
	if err := ts.cancel(id); err == nil {
		t.Error("canceled a task that cannot be")
	}
	close(block)
	if task := waitDone(t, &ts, id); task.Error != "boom" {
		t.Errorf("plain task error: %q", task.Error)
	}
}
