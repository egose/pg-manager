package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPersistentManagerRestoresJobsAndIdempotency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "jobs.json")
	store, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewPersistentManager(time.Second, store)
	if err != nil {
		t.Fatal(err)
	}
	request := Submission{Action: "switchover", Target: "gold/database/example", TargetInstance: "replica-0", IdempotencyKey: "request-1"}
	started, created, err := manager.Start(request, func(context.Context, Reporter) error { return nil })
	if err != nil || !created {
		t.Fatalf("Start() created = %v, error = %v", created, err)
	}
	waitForStatus(t, manager, started.ID, StatusSucceeded)
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	restored, err := NewPersistentManager(time.Second, store)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	job, ok := restored.Get(started.ID)
	if !ok || job.Status != StatusSucceeded || job.Phase != PhaseSettled || job.TargetInstance != request.TargetInstance {
		t.Fatalf("restored job = %+v, %v", job, ok)
	}
	runner := func(context.Context, Reporter) error {
		t.Fatal("idempotent replay executed the runner")
		return nil
	}
	replayed, created, err := restored.Start(request, runner)
	if err != nil || created || replayed.ID != started.ID {
		t.Fatalf("replayed Start() = %+v, %v, %v", replayed, created, err)
	}
	for _, conflictRequest := range []Submission{
		{Action: "shutdown", Target: request.Target, IdempotencyKey: request.IdempotencyKey},
		{Action: request.Action, Target: request.Target, TargetInstance: "replica-1", IdempotencyKey: request.IdempotencyKey},
	} {
		_, _, err := restored.Start(conflictRequest, runner)
		var conflict *IdempotencyConflictError
		if !errors.As(err, &conflict) || conflict.Key != request.IdempotencyKey {
			t.Fatalf("conflict on %+v = %v", conflictRequest, err)
		}
	}
}

func TestPersistentManagerMarksStoredRunningJobInterrupted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	store, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.Save(Snapshot{
		Jobs: []Job{
			{ID: "job-1", Action: "promote-standby", Target: "golddr/database/example", Status: StatusRunning, Phase: PhaseAccepted, CreatedAt: now, UpdatedAt: now},
			{ID: "job-2", Action: "start", Target: "gold/database/example", Status: StatusRunning, Phase: PhaseSubmitting, CreatedAt: now, UpdatedAt: now},
			{ID: "legacy", Action: "start", Target: "test/database/example", Status: StatusRunning, CreatedAt: now, UpdatedAt: now},
		},
		Keys: map[string]string{"request-1": "job-1"},
	}); err != nil {
		t.Fatal(err)
	}
	manager, err := NewPersistentManager(time.Second, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	snapshot, err := store.Load()
	if err != nil || len(snapshot.Jobs) != 3 {
		t.Fatalf("persisted recovery = %+v, %v", snapshot, err)
	}
	expectedPhases := map[string]Phase{"job-1": PhaseAccepted, "job-2": PhaseUnknown, "legacy": PhaseUnknown}
	for _, job := range snapshot.Jobs {
		if job.Status != StatusInterrupted || job.Phase != expectedPhases[job.ID] {
			t.Fatalf("recovered job = %+v", job)
		}
	}
}

func TestPersistentManagerRecoversIncompleteLegacyJob(t *testing.T) {
	store, err := NewFileStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := Job{ID: "legacy", Target: "gold/database/example", Status: StatusRunning, CreatedAt: time.Now().UTC()}
	if err := store.Save(Snapshot{Jobs: []Job{legacy}, Keys: map[string]string{"legacy-key": legacy.ID}}); err != nil {
		t.Fatal(err)
	}
	manager, err := NewPersistentManager(time.Second, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	job, ok := manager.Get(legacy.ID)
	if !ok || job.Status != StatusFailed || job.Message != incompleteJobMessage {
		t.Fatalf("legacy recovery = %+v, %t", job, ok)
	}
	snapshot, err := store.Load()
	if err != nil || len(snapshot.Jobs) != 1 || snapshot.Jobs[0].Status != StatusFailed || snapshot.Keys["legacy-key"] != legacy.ID {
		t.Fatalf("persisted legacy recovery = %+v, %v", snapshot, err)
	}
}

func TestPersistentManagerPrunesSubmissionAndRecovery(t *testing.T) {
	for _, phase := range []string{"submission", "recovery"} {
		t.Run(phase, func(t *testing.T) {
			store, err := NewFileStore(filepath.Join(t.TempDir(), "jobs.json"))
			if err != nil {
				t.Fatal(err)
			}
			count := historyLimit
			if phase == "recovery" {
				count++
			}
			if err := store.Save(historySnapshot(count)); err != nil {
				t.Fatal(err)
			}
			manager, err := NewPersistentManager(time.Minute, store)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if phase == "submission" {
				_, _, err := manager.Start(Submission{Action: "start", Target: "gold/database/example", IdempotencyKey: "new-key"}, func(ctx context.Context, _ Reporter) error {
					<-ctx.Done()
					return ctx.Err()
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Jobs) != historyLimit || len(snapshot.Keys) != historyLimit || len(manager.List()) != historyLimit {
				t.Fatalf("retention: disk jobs=%d, disk keys=%d, memory=%d", len(snapshot.Jobs), len(snapshot.Keys), len(manager.List()))
			}
			if _, ok := manager.Get("job-0"); ok || snapshot.Keys["job-0"] != "" || snapshot.Jobs[0].ID != "job-1" {
				t.Fatal("oldest job or its key survived eviction")
			}
		})
	}
}

func TestCloseInterruptsRunningJob(t *testing.T) {
	manager := NewManager(time.Minute)
	started := make(chan struct{})
	job, _, err := manager.Start(Submission{Action: "start", Target: "gold/database/example"}, func(ctx context.Context, _ Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	stored, _ := manager.Get(job.ID)
	if stored.Status != StatusInterrupted || stored.Phase != PhaseNotSubmitted {
		t.Fatalf("job after Close() = %+v", stored)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestFileStorePermissionsAndValidation(t *testing.T) {
	if _, err := NewFileStore("relative/jobs.json"); err == nil {
		t.Fatal("relative store path was accepted")
	}
	path := filepath.Join(t.TempDir(), "nested", "jobs.json")
	store, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(Snapshot{Jobs: []Job{}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %o", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("store directory entries = %v, %v", entries, err)
	}
	if err := os.WriteFile(path, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Fatal("corrupt store was accepted")
	}
}

func TestFileStoreRejectsOversizedSaveWithoutReplacingLastSnapshot(t *testing.T) {
	store, err := NewFileStore(filepath.Join(t.TempDir(), "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.maxBytes = 512
	previous := Snapshot{Jobs: []Job{{ID: "previous", Status: StatusSucceeded, Message: "completed"}}}
	if err := store.Save(previous); err != nil {
		t.Fatal(err)
	}
	tooLarge := Snapshot{Jobs: []Job{{ID: "oversized", Message: strings.Repeat("x", int(store.maxBytes))}}}
	if err := store.Save(tooLarge); err == nil || !strings.Contains(err.Error(), "exceeds 512 bytes") {
		t.Fatalf("oversized save error = %v", err)
	}
	loaded, err := store.Load()
	if err != nil || len(loaded.Jobs) != 1 || loaded.Jobs[0].ID != "previous" {
		t.Fatalf("last readable snapshot = %+v, %v", loaded, err)
	}
}

func TestStartDoesNotRunWhenInitialPersistenceFails(t *testing.T) {
	manager, err := NewPersistentManager(time.Second, failingStore{snapshot: historySnapshot(historyLimit)})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if _, _, err := manager.Start(Submission{Action: "start", Target: "gold/database/example"}, func(context.Context, Reporter) error {
		called = true
		return nil
	}); err == nil {
		t.Fatal("Start() accepted a job that could not be persisted")
	}
	if called || len(manager.List()) != historyLimit {
		t.Fatal("runner or new job survived an initial persistence failure, or prior history was lost")
	}
	if _, ok := manager.Get("job-0"); !ok {
		t.Fatal("oldest record was evicted despite the store failure")
	}
}

type failingStore struct{ snapshot Snapshot }

func (s failingStore) Load() (Snapshot, error) { return s.snapshot, nil }
func (failingStore) Save(Snapshot) error       { return errors.New("injected store failure") }

func historySnapshot(count int) Snapshot {
	snapshot := Snapshot{Jobs: make([]Job, count), Keys: make(map[string]string, count)}
	for index := range snapshot.Jobs {
		id := fmt.Sprintf("job-%d", index)
		createdAt := time.Unix(int64(index+1), 0).UTC()
		snapshot.Jobs[index] = Job{ID: id, Action: "start", Target: "gold/database/example", Status: StatusSucceeded, CreatedAt: createdAt, UpdatedAt: createdAt}
		snapshot.Keys[id] = id
	}
	return snapshot
}

func waitForStatus(t *testing.T, manager *Manager, id string, expected Status) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		job, ok := manager.Get(id)
		if ok && job.Status == expected {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("job %s did not reach %s", id, expected)
}
