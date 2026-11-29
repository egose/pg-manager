package jobs

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const maximumStoreBytes = 64 << 20

// FileStore persists one JSON snapshot through atomic rename.
type FileStore struct {
	path     string
	maxBytes int64
}

func NewFileStore(path string) (*FileStore, error) {
	if path == "" {
		return nil, fmt.Errorf("job store path is required")
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("job store path must be absolute: %s", path)
	}
	return &FileStore{path: filepath.Clean(path), maxBytes: maximumStoreBytes}, nil
}

func (s *FileStore) Load() (Snapshot, error) {
	file, err := os.Open(s.path)
	if os.IsNotExist(err) {
		return Snapshot{Jobs: []Job{}, Keys: map[string]string{}}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if info.Size() > s.maxBytes {
		return Snapshot{}, fmt.Errorf("job store exceeds %d bytes", s.maxBytes)
	}
	decoder := json.NewDecoder(io.LimitReader(file, s.maxBytes))
	var snapshot Snapshot
	if err := decoder.Decode(&snapshot); err != nil {
		return Snapshot{}, fmt.Errorf("decode %s: %w", s.path, err)
	}
	if snapshot.Jobs == nil {
		snapshot.Jobs = []Job{}
	}
	if snapshot.Keys == nil {
		snapshot.Keys = map[string]string{}
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Snapshot{}, fmt.Errorf("decode %s: multiple JSON values or oversized input", s.path)
	}
	return snapshot, nil
}

func (s *FileStore) Save(snapshot Snapshot) error {
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create job store directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".pg-manager-jobs-")
	if err != nil {
		return fmt.Errorf("create temporary job store: %w", err)
	}
	temporaryPath := temporary.Name()
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return err
	}
	encoder := json.NewEncoder(temporary)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(snapshot); err != nil {
		return fmt.Errorf("encode job store: %w", err)
	}
	info, err := temporary.Stat()
	if err != nil {
		return fmt.Errorf("check job store size: %w", err)
	}
	if info.Size() > s.maxBytes {
		return fmt.Errorf("job store exceeds %d bytes", s.maxBytes)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync job store: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close job store: %w", err)
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace job store: %w", err)
	}
	committed = true
	return nil
}
