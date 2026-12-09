package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"gitea-actions-vm/internal/boltstore"
)

const stateFileName = "state.json"
const stateVersion = 1

// Instance is one managed runner VM.  Everything needed to clean it up is
// recorded here, so a controller restart adopts the existing VMs instead of
// leaking them.
type Instance struct {
	Name       string    `json:"name"`
	UUID       string    `json:"uuid"`
	IP         string    `json:"ip"`
	MAC        string    `json:"mac"`
	PrefixLen  int       `json:"prefix_len"`
	Gateway    string    `json:"gateway"`
	OSID       string    `json:"os_id"`
	JobID      int64     `json:"job_id,omitempty"`
	RunID      int64     `json:"run_id,omitempty"`
	Repo       string    `json:"repo,omitempty"`
	ImageID    string    `json:"image_id,omitempty"`
	Profile    string    `json:"profile,omitempty"`
	Bridge     string    `json:"bridge,omitempty"`
	Network    string    `json:"network,omitempty"`
	DHCP       bool      `json:"dhcp,omitempty"`
	Labels     []string  `json:"labels,omitempty"`
	VCPUs      int       `json:"vcpus,omitempty"`
	MemoryMB   uint64    `json:"memory_mb,omitempty"`
	DiskGB     uint64    `json:"disk_gb,omitempty"`
	Pool       string    `json:"storage_pool"`
	RootVolume string    `json:"root_volume"`
	SeedVolume string    `json:"seed_volume"`
	CreatedAt  time.Time `json:"created_at"`
	Runner     bool      `json:"runner"`
}

// Age returns how long the instance has existed.
func (i Instance) Age() time.Duration { return time.Since(i.CreatedAt) }

// AgeString is a compact form for the CLI table.
func (i Instance) AgeString() string { return shortDuration(i.Age()) }

func shortDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

type stateFile struct {
	Version   int                 `json:"version"`
	UpdatedAt time.Time           `json:"updated_at"`
	Instances map[string]Instance `json:"instances"`
	Pending   []JobRequest        `json:"pending,omitempty"`
}

// Store owns the on-disk state file.
type Store struct {
	path  string
	bolt  *boltstore.Store
	mu    sync.Mutex
	state stateFile
}

// OpenStoreBolt loads the controller state from bbolt, importing a legacy
// state.json exactly once when the bucket is empty.
func OpenStoreBolt(store *boltstore.Store, legacyPath string) (*Store, error) {
	if store == nil {
		return nil, errors.New("state: nil bolt store")
	}
	loaded := stateFile{Version: stateVersion, Instances: map[string]Instance{}}
	data, err := store.LoadState()
	if err != nil {
		return nil, fmt.Errorf("loading state from controller database: %w", err)
	}
	if data != nil {
		if err := json.Unmarshal(data, &loaded); err != nil {
			return nil, fmt.Errorf("parsing controller state: %w", err)
		}
	} else if legacyPath != "" {
		if legacy, err := os.ReadFile(legacyPath); err == nil {
			if err := json.Unmarshal(legacy, &loaded); err != nil {
				return nil, fmt.Errorf("parsing legacy %s: %w", legacyPath, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("reading legacy %s: %w", legacyPath, err)
		}
	}
	if loaded.Version != stateVersion {
		return nil, fmt.Errorf("unsupported state version %d", loaded.Version)
	}
	if loaded.Instances == nil {
		loaded.Instances = map[string]Instance{}
	}
	out := &Store{path: legacyPath, bolt: store, state: loaded}
	if data == nil {
		if err := out.saveLocked(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// OpenStore loads (or initialises) the state file inside dir.
func OpenStore(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("state directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating state directory %s: %w", dir, err)
	}
	store := &Store{
		path: filepath.Join(dir, stateFileName),
		state: stateFile{
			Version:   stateVersion,
			Instances: map[string]Instance{},
		},
	}

	data, err := os.ReadFile(store.path)
	switch {
	case err == nil:
		var loaded stateFile
		if err := json.Unmarshal(data, &loaded); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", store.path, err)
		}
		if loaded.Version != stateVersion {
			return nil, fmt.Errorf("unsupported state version %d in %s", loaded.Version, store.path)
		}
		if loaded.Instances == nil {
			loaded.Instances = map[string]Instance{}
		}
		store.state = loaded
	case errors.Is(err, os.ErrNotExist):
		// first run
	default:
		return nil, fmt.Errorf("reading %s: %w", store.path, err)
	}
	return store, nil
}

// Path returns the state file path.
func (s *Store) Path() string { return s.path }

// Dir returns the directory holding the state file.
func (s *Store) Dir() string { return filepath.Dir(s.path) }

// Get returns one instance.
func (s *Store) Get(name string) (Instance, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.state.Instances[name]
	return inst, ok
}

// List returns all instances sorted by creation time.
func (s *Store) List() []Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Instance, 0, len(s.state.Instances))
	for _, inst := range s.state.Instances {
		out = append(out, inst)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Name < out[j].Name
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Pending returns a copy of the queued job requests in arrival order.
func (s *Store) Pending() []JobRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]JobRequest(nil), s.state.Pending...)
}

// AddPending appends a queued job unless its ID is already queued.
func (s *Store) AddPending(job JobRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, pending := range s.state.Pending {
		if pending.ID == job.ID {
			return nil
		}
	}
	s.state.Pending = append(s.state.Pending, job)
	return s.saveLocked()
}

// RemovePending drops a queued job by ID.
func (s *Store) RemovePending(jobID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.state.Pending[:0]
	removed := false
	for _, pending := range s.state.Pending {
		if pending.ID == jobID {
			removed = true
			continue
		}
		kept = append(kept, pending)
	}
	if !removed {
		return nil
	}
	s.state.Pending = kept
	return s.saveLocked()
}

// Len returns the number of tracked instances.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.Instances)
}

// Add records an instance and persists the state.
func (s *Store) Add(inst Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.Instances[inst.Name]; exists {
		return fmt.Errorf("instance %s already tracked", inst.Name)
	}
	s.state.Instances[inst.Name] = inst
	return s.saveLocked()
}

// Remove forgets an instance and persists the state.
func (s *Store) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.Instances[name]; !exists {
		return nil
	}
	delete(s.state.Instances, name)
	return s.saveLocked()
}

// saveLocked writes the state file atomically.
func (s *Store) saveLocked() error {
	s.state.Version = stateVersion
	s.state.UpdatedAt = time.Now().UTC()
	if s.bolt != nil {
		data, err := json.Marshal(s.state)
		if err != nil {
			return fmt.Errorf("encoding state: %w", err)
		}
		if err := s.bolt.SaveState(data); err != nil {
			return fmt.Errorf("saving state to controller database: %w", err)
		}
		return nil
	}

	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding state: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(s.Dir(), ".state-*.json")
	if err != nil {
		return fmt.Errorf("creating temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("setting state file permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("writing state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("syncing state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing state file: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replacing state file: %w", err)
	}
	return nil
}
