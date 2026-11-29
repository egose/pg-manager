package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestManagerRunsJobAndReusesIdempotencyKey(t *testing.T) {
	manager := NewManager(time.Second)
	calls := 0
	runner := func(ctx context.Context, report Reporter) error {
		calls++
		return report(PhaseAccepted, "working")
	}
	request := Submission{Action: "start", Target: "default/example", IdempotencyKey: "request-1"}
	first, created, err := manager.Start(request, runner)
	if err != nil || !created {
		t.Fatalf("Start() created = %v, error = %v", created, err)
	}
	if first.Status != StatusRunning || first.Phase != PhaseChecking || first.Message != "" {
		t.Fatalf("Start() should return the submission snapshot: %+v", first)
	}
	second, created, err := manager.Start(request, runner)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("idempotent Start() = %+v, %v, %v", second, created, err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		job, ok := manager.Get(first.ID)
		if ok && job.Status == StatusSucceeded {
			if calls != 1 {
				t.Fatalf("runner calls = %d", calls)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("job did not succeed")
}

func TestManagerRejectsIdempotencyKeyForDifferentTarget(t *testing.T) {
	manager := NewManager(time.Second)
	runner := func(context.Context, Reporter) error { return nil }
	request := Submission{Action: "start", Target: "gold/database/example", IdempotencyKey: "shared-key"}
	if _, _, err := manager.Start(request, runner); err != nil {
		t.Fatal(err)
	}
	request.Target = "golddr/database/example"
	var conflict *IdempotencyConflictError
	if _, _, err := manager.Start(request, runner); !errors.As(err, &conflict) {
		t.Fatal("idempotency key was accepted for a different target")
	}
}

func TestManagerSerializesActionsPerTarget(t *testing.T) {
	manager := NewManager(time.Minute)
	t.Cleanup(func() { _ = manager.Close() })
	release := make(chan struct{})
	request := Submission{Action: "shutdown", Target: "primary/database/example", IdempotencyKey: "shutdown-1"}
	first, _, err := manager.Start(request, func(ctx context.Context, report Reporter) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := func(context.Context, Reporter) error { return nil }
	if replay, created, err := manager.Start(request, runner); err != nil || created || replay.ID != first.ID {
		t.Fatalf("running replay: job=%+v created=%t err=%v", replay, created, err)
	}
	start := Submission{Action: "start", Target: request.Target}
	if _, _, err := manager.Start(start, runner); err == nil {
		t.Fatal("submitted another action on the same target")
	} else {
		var conflict *ActionInProgressError
		if !errors.As(err, &conflict) || conflict.JobID != first.ID {
			t.Fatalf("active job conflict = %v", err)
		}
	}
	if _, _, err := manager.Start(Submission{Action: "start", Target: "standby/database/example"}, runner); err != nil {
		t.Fatalf("independent target was blocked: %v", err)
	}
	close(release)
	waitForStatus(t, manager, first.ID, StatusSucceeded)
	if _, _, err := manager.Start(start, runner); err != nil {
		t.Fatalf("completed job still blocks actions: %v", err)
	}
}

func TestManagerPreservesPatchOutcomeOnFailure(t *testing.T) {
	manager := NewManager(time.Minute)
	t.Cleanup(func() { _ = manager.Close() })
	for _, test := range []struct{ reported, expected Phase }{
		{PhaseChecking, PhaseNotSubmitted},
		{PhaseSubmitting, PhaseUnknown},
		{PhaseRejected, PhaseRejected},
		{PhaseAccepted, PhaseAccepted},
	} {
		t.Run(string(test.reported), func(t *testing.T) {
			started, _, err := manager.Start(Submission{Action: "start", Target: "primary/database/example"}, func(_ context.Context, report Reporter) error {
				if err := report(test.reported, "latest progress"); err != nil {
					return err
				}
				return context.DeadlineExceeded
			})
			if err != nil {
				t.Fatal(err)
			}
			waitForStatus(t, manager, started.ID, StatusFailed)
			job, _ := manager.Get(started.ID)
			if job.Phase != test.expected || job.Message != context.DeadlineExceeded.Error() {
				t.Fatalf("failed job = %+v; expected phase %s", job, test.expected)
			}
		})
	}
}

func TestManagerListReturnsNewestFirst(t *testing.T) {
	manager := NewManager(time.Second)
	for _, key := range []string{"one", "two"} {
		if _, _, err := manager.Start(Submission{Action: "start", Target: key, IdempotencyKey: key}, func(context.Context, Reporter) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(manager.List()); got != 2 {
		t.Fatalf("List() length = %d", got)
	}
}

func TestManagerKeepsRunningJobsAtCapacity(t *testing.T) {
	manager := NewManager(time.Minute)
	defer manager.Close()
	history := historySnapshot(historyLimit)
	for _, job := range history.Jobs {
		job.Status = StatusRunning
		manager.jobs[job.ID] = &job
		manager.keys[job.ID] = job.ID
	}
	runner := func(context.Context, Reporter) error { return nil }
	if _, _, err := manager.Start(Submission{Action: "start", Target: "gold/database/other", IdempotencyKey: "new-key"}, runner); !errors.Is(err, ErrCapacity) {
		t.Fatalf("submitting at capacity: %v", err)
	}
	if len(manager.List()) != historyLimit {
		t.Fatal("submitting at capacity changed history")
	}
	if job, created, err := manager.Start(Submission{Action: "start", Target: "gold/database/example", IdempotencyKey: "job-0"}, runner); err != nil || created || job.ID != "job-0" {
		t.Fatalf("replaying at capacity: job=%+v created=%t err=%v", job, created, err)
	}
}
