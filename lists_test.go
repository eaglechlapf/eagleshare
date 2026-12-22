package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListsAreSharedAndCurrent(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("one.txt", "1")
	c.api(204, "PUT", "/api/files/"+f.ID, map[string]any{"public": true}, nil)
	one, two := a.publicViews(a.store.snapshot()), a.publicViews(a.store.snapshot())
	if len(one) != 1 || one[0] != two[0] {
		t.Fatal("every request makes its own list")
	}
	c.upload("private.txt", "2") // does not change what the public sees
	if a.publicViews(a.store.snapshot())[0] != one[0] {
		t.Error("the list is made again without need")
	}
	shows := func(text string) bool {
		_, page, _ := c.do("GET", "/", nil)
		return strings.Contains(string(page), text)
	}
	var moved struct{ FolderID string }
	c.api(200, "POST", "/api/files/move", map[string]any{"fileIds": []string{f.ID}, "newFolder": "Plans"}, &moved)
	if !shows("Plans") || shows("one.txt") {
		t.Error("the new folder does not show at once")
	}
	c.api(204, "PUT", "/api/files/"+f.ID, map[string]any{"public": false}, nil)
	if shows("Plans") {
		t.Error("an unpublished file still shows")
	}

	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "T", "fileIds": []string{f.ID}}, &sh)
	missing := func() bool { return a.shareViews(a.store.snapshot(), share{ID: sh.ID, FileIDs: sh.FileIDs})[0].Missing }
	if missing() {
		t.Error("the file is there")
	}
	os.Remove(filepath.Join(a.cfg.UploadDir, "one.txt"))
	for _, l := range a.lists.m {
		l.made = l.made.Add(-listAge)
	}
	if !missing() {
		t.Error("a file removed on the host still shows as available")
	}
	for _, l := range a.lists.m {
		l.made = l.made.Add(-listAge)
	}
	if a.dropOldLists(); len(a.lists.m) != 0 {
		t.Errorf("%d old lists stay in memory", len(a.lists.m))
	}
}

func TestMayWrite(t *testing.T) {
	for _, c := range []struct {
		mode         os.FileMode
		owner, group int
		want         bool
	}{
		{0o755, 1000, 1000, true}, {0o755, 0, 0, false}, {0o777, 0, 0, true}, {0o775, 0, 1000, true},
		{0o755, 0, 1000, false}, {0o577, 1000, 1000, false}, {0o700, 1000, 0, true}, {0o722, 0, 0, false},
	} {
		if got := mayWrite(c.mode, c.owner, c.group, 1000, 1000); got != c.want {
			t.Errorf("%o %d:%d: %v", c.mode, c.owner, c.group, got)
		}
	}
}
