package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type file struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`     // what people see and download
	DiskName  string    `json:"diskName"` // name inside the upload folder
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
	Public    bool      `json:"public,omitempty"` // listed on the start page
	FolderID  string    `json:"folderId,omitempty"`
	LinkID    string    `json:"linkId,omitempty"` // the upload link it came through
	LinkTitle string    `json:"linkTitle,omitempty"`

	DeleteFailed bool `json:"deleteFailed,omitempty"`
}

type folder struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type share struct {
	ID           string     `json:"id"`
	Title        string     `json:"title,omitempty"`
	FileIDs      []string   `json:"fileIds"`
	PasswordHash string     `json:"passwordHash,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	Downloads    int64      `json:"downloads"`
}

func (s share) expired(now time.Time) bool {
	return s.ExpiresAt != nil && !now.Before(*s.ExpiresAt)
}

type state struct {
	Files       []file       `json:"files"`
	Trash       []file       `json:"trash,omitempty"` // deleted, but maybe still on the disk
	Shares      []share      `json:"shares"`
	Folders     []folder     `json:"folders,omitempty"`
	UploadLinks []uploadLink `json:"uploadLinks,omitempty"`
	DeviceKey   []byte       `json:"deviceKey,omitempty"` // signs the cookie of known browsers

	version  int           // counts the changes since the start
	replaced chan struct{} // closed as soon as there is a newer state
}

func (s *state) file(id string) (file, bool) {
	for _, f := range s.Files {
		if f.ID == id {
			return f, true
		}
	}
	return file{}, false
}

func (s *state) share(id string) (share, bool) {
	for _, sh := range s.Shares {
		if sh.ID == id {
			return sh, true
		}
	}
	return share{}, false
}

// store keeps all metadata in memory and mirrors it to one JSON file. That is
// plenty for one admin, and unlike a database it needs no file locking, which
// is unreliable on folders shared from Windows.
type store struct {
	writing sync.Mutex // held during an update, while readers go on
	mu      sync.RWMutex
	path    string
	cur     *state // never modified in place, so readers may keep a snapshot
}

func openStore(path string) (*store, error) {
	s := &store{path: path, cur: &state{replaced: make(chan struct{})}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s.cur); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return s, nil
}

func (s *store) snapshot() *state {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

// update applies fn to a copy and only makes it current once it is on disk.
func (s *store) update(fn func(*state) error) error {
	s.writing.Lock()
	defer s.writing.Unlock()
	cur := s.snapshot()
	b, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	next := &state{version: cur.version + 1, replaced: make(chan struct{})}
	if err := json.Unmarshal(b, next); err != nil {
		return err
	}
	if err := fn(next); err != nil {
		return err
	}
	if b, err = json.MarshalIndent(next, "", "  "); err != nil {
		return err
	}
	stop := timeStorage("saving the settings")
	err = writeFileAtomic(s.path, b)
	stop()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cur = next
	s.mu.Unlock()
	close(cur.replaced)
	return nil
}

func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
