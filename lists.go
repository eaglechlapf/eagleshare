package main

import (
	"slices"
	"sync"
	"time"
)

// Everybody who opens a page with files gets the same list in memory. With a
// list for each request, many slow readers of a long page would exhaust it.
// It also spares the disk, which is asked for every file.

const listAge = 10 * time.Second // files removed on the host disappear this late

type fileLists struct {
	mu sync.Mutex
	m  map[string]*fileList
}

type fileList struct {
	mu     sync.Mutex
	state  *state
	source []fileView // before asking the disk, to notice changes
	views  []*fileView
	made   time.Time
}

// cachedViews returns the files that source describes, together with whether
// they are missing on the disk. Nobody may change them. Changes in EagleShare
// show immediately.
func (a *app) cachedViews(key string, s *state, source func() []fileView) []*fileView {
	a.lists.mu.Lock()
	l := a.lists.m[key]
	if l == nil {
		l = &fileList{}
		a.lists.m[key] = l
	}
	a.lists.mu.Unlock()

	l.mu.Lock() // others wait instead of doing the same work
	defer l.mu.Unlock()
	fresh := time.Since(l.made) < listAge
	if fresh && l.state == s {
		return l.views
	}
	files := source()
	if !fresh || !slices.Equal(files, l.source) {
		current := slices.Clone(files)
		l.views = make([]*fileView, len(current))
		for i := range current {
			current[i].Missing = a.missing(current[i].DiskName)
			l.views[i] = &current[i]
		}
		l.source, l.made = files, time.Now()
	}
	l.state = s
	return l.views
}

// dropOldLists frees the memory of lists nobody asks for any more.
func (a *app) dropOldLists() {
	a.lists.mu.Lock()
	defer a.lists.mu.Unlock()
	for key, l := range a.lists.m {
		if !l.mu.TryLock() {
			continue
		}
		if time.Since(l.made) > listAge {
			delete(a.lists.m, key)
		}
		l.mu.Unlock()
	}
}

// publicViews returns the published files that still exist, newest first. All
// public pages get their files here and nowhere else, so none of them can show
// a file that is only shared by link.
func (a *app) publicViews(s *state) []*fileView {
	views := a.cachedViews("public", s, func() []fileView {
		folders := map[string]string{}
		for _, f := range s.Folders {
			folders[f.ID] = f.Name
		}
		var files []fileView
		for _, f := range s.Files {
			if f.Public {
				v := describe(f)
				v.Folder = folders[f.FolderID]
				v.search = searchKey(v.Name + "\n" + v.Folder)
				files = append(files, v)
			}
		}
		newestFirst(files)
		return files
	})
	return selectViews(views, func(f *fileView) bool { return !f.Missing })
}

// shareViews returns the files of a share, also those that are missing.
func (a *app) shareViews(s *state, sh share) []*fileView {
	return a.cachedViews("share "+sh.ID, s, func() []fileView {
		byID := make(map[string]file, len(s.Files))
		for _, f := range s.Files {
			byID[f.ID] = f
		}
		var files []fileView
		for _, id := range sh.FileIDs {
			if f, ok := byID[id]; ok {
				files = append(files, describe(f))
			}
		}
		return files
	})
}

func selectViews(views []*fileView, match func(*fileView) bool) []*fileView {
	var matches []*fileView
	for _, v := range views {
		if match(v) {
			matches = append(matches, v)
		}
	}
	return matches
}
