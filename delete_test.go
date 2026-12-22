package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeletingSeveralFiles(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	var ids, names []string
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt"} {
		f := c.upload(name, "x")
		ids, names = append(ids, f.ID), append(names, f.DiskName)
	}
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": ids[:2]}, nil)
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": ids[1:3]}, nil)
	remove := func(ids ...string) {
		t.Helper()
		c.api(204, "POST", "/api/files/delete", map[string]any{"fileIds": ids}, nil)
	}

	// The disk hangs: the answer comes nevertheless, and the name stays taken.
	a.trashMu.Lock()
	remove(ids[0], ids[1], "unknown")
	remove(ids[0]) // again, for example because the answer got lost
	s := a.store.snapshot()
	if len(s.Files) != 2 || len(s.Trash) != 2 || len(s.Shares) != 1 || len(s.Shares[0].FileIDs) != 1 || s.Shares[0].FileIDs[0] != ids[2] {
		t.Errorf("left: %v %v, trash: %v", s.Files, s.Shares, s.Trash)
	}
	if err := os.Remove(filepath.Join(a.cfg.UploadDir, names[0])); err != nil {
		t.Fatal(err)
	}
	if f := c.upload("A.txt", "new"); f.DiskName != "A (2).txt" {
		t.Errorf("new file is called %q", f.DiskName)
	}
	a.trashMu.Unlock()
	a.emptyTrash()
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, names[1])); !os.IsNotExist(err) {
		t.Error("deleted file is still on disk")
	}

	// c cannot be deleted, because a folder with content is in its place.
	blocked := filepath.Join(a.cfg.UploadDir, names[2])
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(blocked, "content"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.api(204, "PUT", "/api/files/"+ids[2], map[string]any{"public": true}, nil)
	remove(ids[2])
	a.emptyTrash()
	s = a.store.snapshot()
	if f, ok := s.file(ids[2]); !ok || !f.DeleteFailed || f.Public || len(s.Trash) != 0 || len(s.Shares) != 0 {
		t.Errorf("after the failure: %v, trash: %v", s.Files, s.Trash)
	}

	// Whatever was left in the trash is removed after a restart.
	a.trashMu.Lock()
	remove(ids[3])
	st, err := openStore(a.store.path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := newApp(a.cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	next.emptyTrash()
	a.trashMu.Unlock()
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, names[3])); !os.IsNotExist(err) || len(st.snapshot().Trash) != 0 {
		t.Error("deleted file is still there after a restart")
	}
	a.emptyTrash()
}

func TestUploadStartsWithoutWaitingForTheDisk(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	for range cap(diskSlots) {
		diskSlots <- struct{}{} // the disk hangs
	}
	var first, second struct{ ID string }
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "a.txt", "size": 0}, &first)
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "b.txt", "size": 0}, &second)
	c.api(204, "DELETE", "/api/uploads/"+second.ID, nil, nil)
	time.AfterFunc(50*time.Millisecond, func() {
		for range cap(diskSlots) {
			<-diskSlots
		}
	})
	c.api(201, "POST", "/api/uploads/"+first.ID+"/complete", nil, nil)

	// The cancelled one leaves nothing behind.
	for i := 0; ; i++ {
		left, err := os.ReadDir(filepath.Join(a.cfg.UploadDir, partsDir))
		if err == nil && len(left) == 0 {
			break
		}
		if i == 100 {
			t.Fatalf("left: %v %v", left, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// An error of the disk reaches the browser with the next request.
	if err := os.RemoveAll(filepath.Join(a.cfg.UploadDir, partsDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.cfg.UploadDir, partsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "c.txt", "size": 0}, &first)
	c.api(500, "POST", "/api/uploads/"+first.ID+"/complete", nil, nil)
	c.api(404, "POST", "/api/uploads/"+first.ID+"/complete", nil, nil)
}
