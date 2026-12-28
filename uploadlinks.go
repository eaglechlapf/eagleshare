package main

import (
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// An upload link lets people without an account send files. They can only add
// files: nothing here ever shows a visitor what has arrived before.

const (
	// Visitors are strangers, so some limits hold even if the admin sets none.
	maxFilesPerLink   = 1000    // also the most the admin can choose
	minFreeSpace      = 1 << 30 // visitors never fill the disk beyond this
	maxVisitorUploads = 50      // unfinished ones, the admin keeps the other slots
	maxUploadsPerLink = 20
	visitorIdleTime   = 10 * time.Minute // then an abandoned upload frees its place
)

type uploadLink struct {
	ID           string     `json:"id"`
	Title        string     `json:"title,omitempty"`
	PasswordHash string     `json:"passwordHash,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	MaxFileSize  int64      `json:"maxFileSize,omitempty"` // in bytes, 0 means no limit
	MaxFiles     int        `json:"maxFiles,omitempty"`    // 0 means maxFilesPerLink
	Received     int        `json:"received"`              // stays when the admin deletes files
	CreatedAt    time.Time  `json:"createdAt"`
	FolderID     string     `json:"folderId,omitempty"` // where its files go, set by the first one
}

func (l uploadLink) expired(now time.Time) bool {
	return l.ExpiresAt != nil && !now.Before(*l.ExpiresAt)
}

func (l uploadLink) remaining() int {
	limit := l.MaxFiles
	if limit == 0 {
		limit = maxFilesPerLink
	}
	return max(limit-l.Received, 0)
}

func (s *state) uploadLink(id string) (uploadLink, bool) {
	for _, l := range s.UploadLinks {
		if l.ID == id {
			return l, true
		}
	}
	return uploadLink{}, false
}

// sizeLimit combines the limits of the link and the server. 0 means none.
func (a *app) sizeLimit(l uploadLink) int64 {
	if l.MaxFileSize == 0 || (a.cfg.MaxFileSize > 0 && a.cfg.MaxFileSize < l.MaxFileSize) {
		return a.cfg.MaxFileSize
	}
	return l.MaxFileSize
}

// --- Admin -----------------------------------------------------------------

type uploadLinkView struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	HasPassword bool       `json:"hasPassword"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	Expired     bool       `json:"expired"`
	MaxFileSize int64      `json:"maxFileSize"`
	MaxFiles    int        `json:"maxFiles"`
	Received    int        `json:"received"`
	CreatedAt   time.Time  `json:"createdAt"`
}

func viewUploadLink(l uploadLink) uploadLinkView {
	return uploadLinkView{l.ID, l.Title, l.PasswordHash != "", l.ExpiresAt, l.expired(time.Now()), l.MaxFileSize, l.MaxFiles, l.Received, l.CreatedAt}
}

type uploadLimits struct {
	MaxFileSize int64 `json:"maxFileSize"`
	MaxFiles    int   `json:"maxFiles"`
}

func (l uploadLimits) check(w http.ResponseWriter) bool {
	if l.MaxFileSize < 0 || l.MaxFiles < 0 || l.MaxFiles > maxFilesPerLink {
		writeError(w, http.StatusBadRequest, "The limits are invalid.")
		return false
	}
	return true
}

func (a *app) handleUploadLinkCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		linkOptions
		uploadLimits
	}
	if !readJSON(w, r, smallBody, &in) || !in.check(w) {
		return
	}
	hash, ok := in.prepare(w, r, nil)
	if !ok {
		return
	}
	l := uploadLink{
		ID: randomID(), Title: in.Title, PasswordHash: hash, ExpiresAt: in.ExpiresAt,
		MaxFileSize: in.MaxFileSize, MaxFiles: in.MaxFiles, CreatedAt: time.Now().UTC(),
	}
	err := a.store.update(func(s *state) error {
		s.UploadLinks = append(s.UploadLinks, l)
		return nil
	})
	if err != nil {
		writeDiskError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewUploadLink(l))
}

func (a *app) handleUploadLinkUpdate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		linkChanges
		uploadLimits
	}
	if !readChanges(w, r, smallBody, &in, "title", "expiresAt", "maxFileSize", "maxFiles") || !in.check(w) {
		return
	}
	id := r.PathValue("id")
	old, ok := a.store.snapshot().uploadLink(id)
	if !ok {
		writeError(w, http.StatusNotFound, "This link no longer exists.")
		return
	}
	hash, ok := in.prepare(w, r, old.ExpiresAt)
	if !ok {
		return
	}
	err := a.store.update(func(s *state) error {
		for i := range s.UploadLinks {
			l := &s.UploadLinks[i]
			if l.ID != id {
				continue
			}
			if in.Title != l.Title {
				l.FolderID = "" // the next file goes to the folder with the new title
			}
			l.Title, l.ExpiresAt = in.Title, in.ExpiresAt
			l.MaxFileSize, l.MaxFiles = in.MaxFileSize, in.MaxFiles
			l.PasswordHash = in.newHash(hash, l.PasswordHash)
			for j := range s.Files {
				if s.Files[j].LinkID == id {
					s.Files[j].LinkTitle = l.Title
				}
			}
			return nil
		}
		return errNotFound
	})
	answerLinkUpdate(w, err)
}

// handleUploadLinkDelete keeps the files that have arrived.
func (a *app) handleUploadLinkDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.store.update(func(s *state) error {
		for i, l := range s.UploadLinks {
			if l.ID == id {
				s.UploadLinks = append(s.UploadLinks[:i], s.UploadLinks[i+1:]...)
				return nil
			}
		}
		return errNotFound
	})
	if err != nil && !errors.Is(err, errNotFound) {
		writeDiskError(w, err)
		return
	}
	a.uploadsMu.Lock()
	for _, u := range a.uploads {
		if u.link == id {
			u.cancelled.Store(true)
		}
	}
	a.uploadsMu.Unlock()
	a.dropCancelledUploads()
	w.WriteHeader(http.StatusNoContent)
}

// --- Visitors --------------------------------------------------------------

type uploadPage struct {
	Title     string
	SizeLimit int64
	Counted   bool // the admin has limited the number of files
	Remaining int
	ExpiresAt *time.Time
}

// findUploadLink answers the same for unknown and expired links.
func (a *app) findUploadLink(w http.ResponseWriter, r *http.Request) (uploadLink, bool) {
	l, ok := a.store.snapshot().uploadLink(r.PathValue("link"))
	if !ok || l.expired(time.Now()) {
		a.renderUnavailable(w, r)
		return uploadLink{}, false
	}
	return l, true
}

func (l uploadLink) gate() gate {
	return gate{ID: l.ID, Hash: l.PasswordHash, Path: "/u/" + l.ID, Upload: true, Title: l.Title}
}

func (a *app) handleUploadPage(w http.ResponseWriter, r *http.Request) {
	l, ok := a.findUploadLink(w, r)
	if !ok {
		return
	}
	if !a.unlocked(r, l.gate()) {
		a.renderGate(w, r, http.StatusOK, l.gate(), "")
		return
	}
	a.render(w, r, http.StatusOK, "upload.html", uploadPage{
		Title: l.Title, SizeLimit: a.sizeLimit(l), Counted: l.MaxFiles > 0, Remaining: l.remaining(), ExpiresAt: l.ExpiresAt,
	})
}

func (a *app) handleUploadPageUnlock(w http.ResponseWriter, r *http.Request) {
	if l, ok := a.findUploadLink(w, r); ok {
		a.unlock(w, r, l.gate())
	}
}

// visitor guards every request that sends a file through a link. An upload
// that started in time may still finish after the link has expired.
func (a *app) visitor(next http.HandlerFunc) http.Handler {
	return requireHeader(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l, ok := a.store.snapshot().uploadLink(r.PathValue("link"))
		if !ok || (l.expired(time.Now()) && !a.uploadIsOpen(r.PathValue("id"), l.ID)) {
			writeError(w, http.StatusNotFound, "This link is not available")
			return
		}
		if !a.unlocked(r, l.gate()) {
			writeError(w, http.StatusUnauthorized, "Please enter the password again.")
			return
		}
		next(w, r)
	}))
}

func (a *app) uploadIsOpen(id, link string) bool {
	a.uploadsMu.Lock()
	defer a.uploadsMu.Unlock()
	u := a.uploads[id]
	return u != nil && u.link == link
}

func (a *app) handleVisitorUploadCreate(w http.ResponseWriter, r *http.Request) {
	a.dropStaleVisitorUploads()
	a.createUpload(w, r, r.PathValue("link"))
}

// admitVisitor decides whether another file may start. The caller holds
// uploadsMu, so unfinished uploads count and parallel requests cannot get more
// than the link allows.
func (a *app) admitVisitor(w http.ResponseWriter, linkID string, size int64) bool {
	l, ok := a.store.snapshot().uploadLink(linkID)
	if !ok || l.expired(time.Now()) {
		writeError(w, http.StatusNotFound, "This link is not available")
		return false
	}
	if limit := a.sizeLimit(l); limit > 0 && size > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "The file is too large for this link.")
		return false
	}
	visitors, sameLink, expected := 0, 0, size
	for _, u := range a.uploads {
		expected += u.size - u.arrived.Load()
		if u.link == "" {
			continue
		}
		visitors++
		if u.link == linkID {
			sameLink++
		}
	}
	if l.remaining() == 0 {
		writeError(w, http.StatusForbidden, "This link does not accept any more files.")
		return false
	}
	if sameLink >= l.remaining() {
		writeError(w, http.StatusForbidden, "All remaining places are taken by unfinished uploads. Please try again later.")
		return false
	}
	if sameLink >= maxUploadsPerLink || visitors >= maxVisitorUploads {
		writeError(w, http.StatusTooManyRequests, "Too many unfinished uploads.")
		return false
	}
	free, known := a.freeSpace()
	if !known && (a.sizeLimit(l) == 0 || l.MaxFiles == 0) {
		log.Printf("Upload through link %q refused: the disk does not report its free space, so the link needs a size limit and a number of files", l.Title)
		writeError(w, http.StatusInsufficientStorage, "The server does not know how much space is left. This link needs limits for the size and number of files.")
		return false
	}
	// expected < 0: absurd sizes that add up to an overflow
	if known && (expected < 0 || expected > free-minFreeSpace) {
		log.Printf("Upload through a link refused: not enough free disk space for %d bytes", size)
		writeError(w, http.StatusInsufficientStorage, "The server has run out of disk space.")
		return false
	}
	return true
}

var errLinkFull = errors.New("upload link is full")

// receive counts a finished file and notes on it where it came from.
func (s *state) receive(linkID string, f *file) error {
	for i := range s.UploadLinks {
		l := &s.UploadLinks[i]
		if l.ID != linkID {
			continue
		}
		if l.remaining() == 0 {
			return errLinkFull
		}
		l.Received++
		f.LinkID, f.LinkTitle = l.ID, l.Title
		if _, ok := s.folder(l.FolderID); !ok {
			l.FolderID = s.folderNamed(l.Title)
		}
		f.FolderID = l.FolderID
		return nil
	}
	return errNotFound
}

// finishVisitorUpload tells the visitor nothing but how many files may follow.
func (a *app) finishVisitorUpload(w http.ResponseWriter, r *http.Request, f file) {
	l, _ := a.store.snapshot().uploadLink(f.LinkID)
	log.Printf("Received %q through upload link %q from %s", f.Name, l.Title, a.clientKey(r))
	writeJSON(w, http.StatusCreated, map[string]any{"remaining": l.remaining()})
}

func (a *app) dropStaleVisitorUploads() {
	a.dropUploads(func(u *upload) bool { return u.link != "" && time.Since(u.used) > visitorIdleTime })
}

// freeDiskSpace reports false if the file system does not say.
func freeDiskSpace(dir string) (int64, bool) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil || fs.Blocks == 0 {
		return 0, false
	}
	return int64(uint64(fs.Bavail) * uint64(fs.Bsize)), true
}

// Windows acts on these files as soon as somebody opens the folder that holds
// them, for example by signing in to a server the sender has chosen.
var activeOnWindows = map[string]bool{
	".lnk": true, ".url": true, ".scf": true, ".inf": true, ".website": true, ".theme": true, ".themepack": true, ".deskthemepack": true,
	".library-ms": true, ".search-ms": true, ".searchconnector-ms": true, ".contact": true, ".settingcontent-ms": true, ".appref-ms": true,
}

// harmlessName is the name on the disk and in downloads for a file from a
// visitor. The pages show the original name.
func harmlessName(name string) string {
	if activeOnWindows[strings.ToLower(filepath.Ext(name))] || strings.EqualFold(name, "desktop.ini") {
		return name + ".blocked"
	}
	return name
}

func (f file) downloadName() string {
	if f.LinkID != "" {
		return harmlessName(f.Name)
	}
	return f.Name
}
