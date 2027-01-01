package store

import (
	"context"
	"testing"
)

func sampleTaskRow(id string) TaskRow {
	return TaskRow{
		TaskID: id, Type: "observer.reconcile_now", Version: 1, Args: `{}`,
		IssuedAtMS: 1000, ExpiresAtMS: 2000, CentralKeyID: "k", Signature: "sig",
	}
}

func TestTaskInboxLifecycleAndDuplicateDelivery(t *testing.T) {
	s := openWriter(t)
	ctx := context.Background()
	r1 := sampleTaskRow("task_1")
	r2 := sampleTaskRow("task_2")
	r2.ReceivedAtMS = 0

	existing, err := s.EnsureTask(ctx, r1, 100)
	if err != nil || existing != nil {
		t.Fatalf("first EnsureTask = %+v, %v; want inserted", existing, err)
	}
	existing, err = s.EnsureTask(ctx, r1, 150)
	if err != nil || existing == nil || existing.TaskID != "task_1" || existing.State != TaskStateReceived || existing.ReceivedAtMS != 100 {
		t.Fatalf("duplicate EnsureTask = %+v, %v; want existing received row", existing, err)
	}
	if _, err := s.EnsureTask(ctx, r2, 200); err != nil {
		t.Fatal(err)
	}

	runnable, err := s.RunnableTasks(ctx, 10)
	if err != nil || len(runnable) != 2 || runnable[0].TaskID != "task_1" || runnable[1].TaskID != "task_2" {
		t.Fatalf("RunnableTasks = %+v (%v), want task_1 then task_2", runnable, err)
	}
	if err := s.MarkTaskExecuting(ctx, "task_1", 110); err != nil {
		t.Fatal(err)
	}
	// A task left in 'executing' by a crash is runnable again.
	runnable, err = s.RunnableTasks(ctx, 10)
	if err != nil || len(runnable) != 2 || runnable[0].State != TaskStateExecuting || runnable[0].StartedAtMS == nil || *runnable[0].StartedAtMS != 110 {
		t.Fatalf("executing recovery = %+v (%v)", runnable, err)
	}
	if err := s.CompleteTask(ctx, "task_1", TaskStateDone, `{"result":1}`, 120); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTask(ctx, "task_2", TaskStateRejected, `{"result":2}`, 130); err != nil {
		t.Fatal(err)
	}

	up, err := s.UnuploadedResults(ctx, 10)
	if err != nil || len(up) != 2 || up[0].TaskID != "task_1" || up[1].TaskID != "task_2" {
		t.Fatalf("UnuploadedResults = %+v (%v)", up, err)
	}
	if err := s.MarkTaskUploaded(ctx, "task_1", 140); err != nil {
		t.Fatal(err)
	}
	up, err = s.UnuploadedResults(ctx, 10)
	if err != nil || len(up) != 1 || up[0].TaskID != "task_2" {
		t.Fatalf("after upload: %+v (%v), want task_2", up, err)
	}
	// Duplicate delivery of a terminal task re-marks its stored result for
	// upload without re-executing it.
	existing, err = s.EnsureTask(ctx, sampleTaskRow("task_1"), 500)
	if err != nil || existing == nil || existing.State != TaskStateDone || existing.ResultJSON != `{"result":1}` || existing.UploadedAtMS != nil {
		t.Fatalf("duplicate terminal EnsureTask = %+v (%v), want done with upload reset", existing, err)
	}
	up, err = s.UnuploadedResults(ctx, 10)
	if err != nil || len(up) != 2 {
		t.Fatalf("unuploaded after duplicate terminal = %+v (%v), want 2", up, err)
	}
	if runnable, _ := s.RunnableTasks(ctx, 10); len(runnable) != 0 {
		t.Fatalf("terminal tasks still runnable: %+v", runnable)
	}
}
