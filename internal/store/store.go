// Package store keeps the configured TVs in tvs.json inside the plugin data dir.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// FileName is the store file inside the data dir.
const FileName = "tvs.json"

// FamilyLGWebOS is the only TV family so far.
const FamilyLGWebOS = "lg-webos"

// TV is one configured television.
type TV struct {
	ID     string `json:"id"`     // short and stable, e.g. "living-room"
	Name   string `json:"name"`   // what people call it, e.g. "Living room TV"
	Family string `json:"family"` // FamilyLGWebOS
	Host   string `json:"host"`   // IP address on the LAN
	MAC    string `json:"mac"`    // for Wake-on-LAN; two addresses, comma-separated, when the TV did not say which interface it is on
	Model  string `json:"model"`  // e.g. "49XX0000-ZZ"
	Key    string `json:"key"`    // the pairing credential the TV issued; secret
}

// ErrNotFound means no TV has the given id.
var ErrNotFound = errors.New("no such TV")

// ErrExists means the id is already taken.
var ErrExists = errors.New("a TV with this id already exists")

type file struct {
	TVs []TV `json:"tvs"`
}

// Store reads and writes tvs.json. Every call reads the file again, so edits by hand are
// picked up; writes are atomic and keep the file at mode 0600.
type Store struct {
	path string
	mu   sync.Mutex
}

// New returns the store for dir/tvs.json. The file is created on the first write.
func New(dir string) *Store {
	return &Store{path: filepath.Join(dir, FileName)}
}

// List returns every TV in the order they were added.
func (s *Store) List() ([]TV, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// Get returns the TV with the given id.
func (s *Store) Get(id string) (TV, error) {
	tvs, err := s.List()
	if err != nil {
		return TV{}, err
	}
	i := slices.IndexFunc(tvs, func(t TV) bool { return t.ID == id })
	if i < 0 {
		return TV{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return tvs[i], nil
}

// Add appends a new TV; its id must be free.
func (s *Store) Add(t TV) error {
	if t.ID == "" {
		return errors.New("store: TV id is empty")
	}
	return s.modify(func(tvs []TV) ([]TV, error) {
		if slices.ContainsFunc(tvs, func(x TV) bool { return x.ID == t.ID }) {
			return nil, fmt.Errorf("%w: %q", ErrExists, t.ID)
		}
		return append(tvs, t), nil
	})
}

// Update changes the TV with the given id in place; fn must not change the id.
func (s *Store) Update(id string, fn func(*TV)) (TV, error) {
	var out TV
	err := s.modify(func(tvs []TV) ([]TV, error) {
		i := slices.IndexFunc(tvs, func(t TV) bool { return t.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, id)
		}
		fn(&tvs[i])
		tvs[i].ID = id
		out = tvs[i]
		return tvs, nil
	})
	return out, err
}

// Remove deletes the TV with the given id.
func (s *Store) Remove(id string) error {
	return s.modify(func(tvs []TV) ([]TV, error) {
		i := slices.IndexFunc(tvs, func(t TV) bool { return t.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, id)
		}
		return slices.Delete(tvs, i, i+1), nil
	})
}

func (s *Store) modify(fn func([]TV) ([]TV, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tvs, err := s.load()
	if err != nil {
		return err
	}
	tvs, err = fn(tvs)
	if err != nil {
		return err
	}
	return s.save(tvs)
}

func (s *Store) load() ([]TV, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("store: %s: %w", s.path, err)
	}
	return f.TVs, nil
}

// save writes the file through a temporary file in the same dir and a rename.
func (s *Store) save(tvs []TV) error {
	if tvs == nil {
		tvs = []TV{}
	}
	raw, err := json.MarshalIndent(file{TVs: tvs}, "", "  ")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	tmp, err := os.CreateTemp(dir, FileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}
