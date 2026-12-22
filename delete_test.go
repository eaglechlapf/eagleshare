package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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

	// c cannot be deleted, because a folder with content is in its place.
	blocked := filepath.Join(a.cfg.UploadDir, names[2])
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(blocked, "content"), 0o755); err != nil {
		t.Fatal(err)
	}
	var answer struct{ Failed int }
	remove := func(status int, ids ...string) {
		t.Helper()
		answer.Failed = 0
		c.api(status, "POST", "/api/files/delete", map[string]any{"fileIds": ids}, &answer)
	}
	remove(200, ids[0], ids[1], ids[2], "unknown")
	s := a.store.snapshot()
	if answer.Failed != 1 || len(s.Files) != 2 || len(s.Shares) != 1 || len(s.Shares[0].FileIDs) != 1 || s.Shares[0].FileIDs[0] != ids[2] {
		t.Errorf("%d failed, left: %v %v", answer.Failed, s.Files, s.Shares)
	}
	remove(200, ids[0]) // again, for example because the answer got lost
	remove(500, ids[2])

	// Several pages delete the same file at once.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if status, body, _ := c.do("POST", "/api/files/delete", strings.NewReader(`{"fileIds":["`+ids[3]+`"]}`), "X-EagleShare", "1", "Content-Type", "application/json"); status != 200 {
				t.Errorf("%d %s", status, body)
			}
		})
	}
	wg.Wait()
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, names[3])); !os.IsNotExist(err) {
		t.Error("deleted file is still on disk")
	}
}
