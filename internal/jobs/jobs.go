// Package jobs provides asynchronous, idempotent action execution.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

const historyLimit = 1000
const maxIdempotencyKeyBytes = 256

const incompleteJobMessage = "restored an incomplete legacy job; no action will be resumed"

// ErrCapacity means the job history is full of running actions.
var ErrCapacity = errors.New("all job slots are occupied by running actions")

// ErrIdempotencyKeyTooLong means a new key cannot be retained.
var ErrIdempotencyKeyTooLong = fmt.Errorf("Idempotency-Key must not exceed %d bytes", maxIdempotencyKeyBytes)

// Status is the lifecycle state of an action job.
type Status string

const (
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusFailed      Status = "failed"
	StatusInterrupted Status = "interrupted"
)

// Phase records what is known about the Kubernetes change, independently of job status.
type Phase string

const (
	PhaseChecking     Phase = "checking"
	PhaseSubmitting   Phase = "submitting"
	PhaseNotSubmitted Phase = "not_submitted"
	PhaseRejected     Phase = "rejected"
	PhaseUnknown      Phase = "unknown"
	PhaseAccepted     Phase = "accepted"
	PhaseSettled      Phase = "settled"
)

// Job is a snapshot of an asynchronous action.
type Job struct {
	ID             string    `json:"id"`
	Action         string    `json:"action"`
	Target         string    `json:"target"`
	TargetInstance string    `json:"targetInstance,omitempty"`
	Status         Status    `json:"status"`
	Phase          Phase     `json:"phase"`
	Message        string    `json:"message,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// Submission identifies the action and its replay-relevant inputs.
type Submission struct {
	Action         string
	Target         string
	TargetInstance string
	IdempotencyKey string
}

// Snapshot is the persistable manager state.
type Snapshot struct {
	Jobs []Job             `json:"jobs"`
	Keys map[string]string `json:"keys,omitempty"`
}

// Store persists job snapshots. Implementations must replace snapshots atomically.
type Store interface {
	Load() (Snapshot, error)
	Save(Snapshot) error
}

// Reporter records action progress. A runner must stop before sending a write if
// reporting PhaseSubmitting fails.
type Reporter func(phase Phase, message string) error

// Runner executes one action. The provided context is canceled on timeout or shutdown.
type Runner func(ctx context.Context, report Reporter) error

// IdempotencyConflictError reports reuse of a key for a different operation.
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("idempotency key %q was already used for a different action, target, or requested replica", e.Key)
}

// ActionInProgressError identifies the running job that owns the target.
type ActionInProgressError struct {
	JobID  string
	Target string
}

func (e *ActionInProgressError) Error() string {
	return fmt.Sprintf("an action is already running for %s (job %s)", e.Target, e.JobID)
}

// Manager owns the job registry and its optional persistent store.
type Manager struct {
	mu      sync.RWMutex
	jobs    map[string]*Job
	keys    map[string]string
	timeout time.Duration
	store   Store
	ctx     context.Context
	cancel  context.CancelFunc
	closed  bool
}

func NewManager(timeout time.Duration) *Manager {
	return newManager(timeout, nil)
}

// NewPersistentManager restores a snapshot and marks previously running jobs interrupted.
func NewPersistentManager(timeout time.Duration, store Store) (*Manager, error) {
	if store == nil {
		return nil, fmt.Errorf("job store is required")
	}
	snapshot, err := store.Load()
	if err != nil {
		return nil, fmt.Errorf("load job store: %w", err)
	}
	manager := newManager(timeout, store)
	now := time.Now().UTC()
	changed := false
	for index := range snapshot.Jobs {
		job := snapshot.Jobs[index]
		if job.ID == "" {
			return nil, fmt.Errorf("job store contains an incomplete job")
		}
		if !validStatus(job.Status) {
			return nil, fmt.Errorf("job store contains invalid status %q", job.Status)
		}
		if _, duplicate := manager.jobs[job.ID]; duplicate {
			return nil, fmt.Errorf("job store contains duplicate job ID %q", job.ID)
		}
		if job.Phase == "" {
			job.Phase = PhaseUnknown
			if job.Status == StatusSucceeded {
				job.Phase = PhaseSettled
			}
		}
		switch {
		case job.Action == "" || job.Target == "":
			if job.Status != StatusFailed || job.Message != incompleteJobMessage {
				job.Status = StatusFailed
				job.Phase = PhaseUnknown
				job.Message = incompleteJobMessage
				job.UpdatedAt = now
				changed = true
			}
		case job.Status == StatusRunning:
			job.Status = StatusInterrupted
			job.Phase = unfinishedPhase(job.Phase)
			job.Message = "interrupted by pg-manager restart; Kubernetes reconciliation may still be running"
			job.UpdatedAt = now
			changed = true
		}
		manager.jobs[job.ID] = &job
	}
	for key, id := range snapshot.Keys {
		if _, exists := manager.jobs[id]; exists {
			manager.keys[key] = id
		} else {
			changed = true
		}
	}
	if changed || len(manager.jobs) > historyLimit {
		if err := manager.saveLocked(); err != nil {
			return nil, err
		}
	}
	return manager, nil
}

func newManager(timeout time.Duration, store Store) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		jobs: make(map[string]*Job), keys: make(map[string]string), timeout: timeout,
		store: store, ctx: ctx, cancel: cancel,
	}
}

// Start runs at most one action per target. A matching idempotency key returns the original job.
func (m *Manager) Start(submission Submission, runner Runner) (Job, bool, error) {
	if submission.Action == "" || submission.Target == "" {
		return Job{}, false, fmt.Errorf("job action and target are required")
	}
	if runner == nil {
		return Job{}, false, fmt.Errorf("job runner is required")
	}
	key := submission.IdempotencyKey
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Job{}, false, fmt.Errorf("job manager is shutting down")
	}
	if key != "" {
		if id, ok := m.keys[key]; ok {
			job := *m.jobs[id]
			if job.Action != submission.Action || job.Target != submission.Target || job.TargetInstance != submission.TargetInstance {
				return Job{}, false, &IdempotencyConflictError{Key: key}
			}
			return job, false, nil
		}
	}
	if len(key) > maxIdempotencyKeyBytes {
		return Job{}, false, ErrIdempotencyKeyTooLong
	}
	for _, job := range m.jobs {
		if job.Target == submission.Target && job.Status == StatusRunning {
			return Job{}, false, &ActionInProgressError{JobID: job.ID, Target: job.Target}
		}
	}
	id, err := randomID()
	if err != nil {
		return Job{}, false, err
	}
	now := time.Now().UTC()
	job := &Job{
		ID: id, Action: submission.Action, Target: submission.Target, TargetInstance: submission.TargetInstance,
		Status: StatusRunning, Phase: PhaseChecking, CreatedAt: now, UpdatedAt: now,
	}
	m.jobs[id] = job
	if key != "" {
		m.keys[key] = id
	}
	if err := m.saveLocked(); err != nil {
		delete(m.jobs, id)
		if key != "" {
			delete(m.keys, key)
		}
		return Job{}, false, err
	}

	go m.run(id, runner)
	return *job, true, nil
}

func (m *Manager) run(id string, runner Runner) {
	ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
	defer cancel()
	report := func(phase Phase, message string) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		job := m.jobs[id]
		if job == nil || job.Status != StatusRunning {
			return context.Canceled
		}
		if phase == PhaseSubmitting && ctx.Err() != nil {
			return ctx.Err()
		}
		if job.Phase == phase && job.Message == message {
			return nil
		}
		previous := *job
		job.Phase = phase
		job.Message = message
		job.UpdatedAt = time.Now().UTC()
		if err := m.saveLocked(); err != nil {
			if phase == PhaseSubmitting {
				// The runner will not send the patch without a persisted submission marker.
				*job = previous
			}
			return err
		}
		return nil
	}

	err := ctx.Err()
	if err == nil {
		err = runner(ctx, report)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job := m.jobs[id]
	if job == nil || job.Status != StatusRunning {
		return
	}
	job.UpdatedAt = time.Now().UTC()
	if err != nil {
		job.Status = StatusFailed
		job.Phase = unfinishedPhase(job.Phase)
		job.Message = err.Error()
	} else {
		job.Status = StatusSucceeded
		job.Phase = PhaseSettled
		if job.Message == "" {
			job.Message = "action completed"
		}
	}
	if persistenceError := m.saveLocked(); persistenceError != nil {
		job.Status = StatusFailed
		job.Message = fmt.Sprintf("%s; job result was not saved: %v", job.Message, persistenceError)
	}
}

// Close stops runners and records unfinished jobs as interrupted. It is idempotent.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	m.cancel()
	now := time.Now().UTC()
	for _, job := range m.jobs {
		if job.Status == StatusRunning {
			job.Status = StatusInterrupted
			job.Phase = unfinishedPhase(job.Phase)
			job.Message = "interrupted by pg-manager shutdown; Kubernetes reconciliation may still be running"
			job.UpdatedAt = now
		}
	}
	return m.saveLocked()
}

func unfinishedPhase(phase Phase) Phase {
	switch phase {
	case PhaseChecking:
		return PhaseNotSubmitted
	case PhaseSubmitting:
		return PhaseUnknown
	default:
		return phase
	}
}

// Persistent reports whether a durable store is configured.
func (m *Manager) Persistent() bool { return m.store != nil }

func (m *Manager) Get(id string) (Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return *job, true
}

func (m *Manager) List() []Job {
	m.mu.RLock()
	result := m.listLocked()
	m.mu.RUnlock()
	return result
}

func (m *Manager) listLocked() []Job {
	result := make([]Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		result = append(result, *job)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].ID > result[j].ID
		}
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result
}

func (m *Manager) snapshotLocked(evicted map[string]struct{}) Snapshot {
	snapshot := Snapshot{Jobs: make([]Job, 0, len(m.jobs)-len(evicted)), Keys: make(map[string]string, len(m.keys))}
	for _, job := range m.jobs {
		if _, remove := evicted[job.ID]; !remove {
			snapshot.Jobs = append(snapshot.Jobs, *job)
		}
	}
	for key, id := range m.keys {
		if _, remove := evicted[id]; !remove {
			snapshot.Keys[key] = id
		}
	}
	sort.Slice(snapshot.Jobs, func(i, j int) bool {
		left, right := snapshot.Jobs[i], snapshot.Jobs[j]
		if left.CreatedAt.Equal(right.CreatedAt) {
			return left.ID < right.ID
		}
		return left.CreatedAt.Before(right.CreatedAt)
	})
	return snapshot
}

func (m *Manager) saveLocked() error {
	evicted := m.retentionEvictionsLocked()
	if len(m.jobs)-len(evicted) > historyLimit {
		return ErrCapacity
	}
	if m.store != nil {
		if err := m.store.Save(m.snapshotLocked(evicted)); err != nil {
			return fmt.Errorf("persist job store: %w", err)
		}
	}
	// Commit evictions to memory only after the matching snapshot is saved.
	if len(evicted) > 0 {
		for id := range evicted {
			delete(m.jobs, id)
		}
		for key, id := range m.keys {
			if _, remove := evicted[id]; remove {
				delete(m.keys, key)
			}
		}
	}
	return nil
}

func (m *Manager) retentionEvictionsLocked() map[string]struct{} {
	surplus := len(m.jobs) - historyLimit
	if surplus <= 0 {
		return nil
	}
	evicted := make(map[string]struct{}, surplus)
	newestFirst := m.listLocked()
	for index := len(newestFirst) - 1; index >= 0 && len(evicted) < surplus; index-- {
		job := newestFirst[index]
		if job.Status != StatusRunning {
			evicted[job.ID] = struct{}{}
		}
	}
	return evicted
}

func validStatus(status Status) bool {
	switch status {
	case StatusRunning, StatusSucceeded, StatusFailed, StatusInterrupted:
		return true
	default:
		return false
	}
}

func randomID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate job ID: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
