package main

import (
	"archive/zip"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
)

const downloadIdle = 2 * time.Minute

var errFileGone = errors.New("file does not exist")

// setFiles leaves out duplicates and refuses files that do not exist.
func (sh *share) setFiles(s *state, ids []string) error {
	known := make(map[string]bool, len(s.Files))
	for _, f := range s.Files {
		known[f.ID] = true
	}
	seen := map[string]bool{}
	sh.FileIDs = nil
	for _, id := range ids {
		if !known[id] {
			return errFileGone
		}
		if !seen[id] {
			seen[id] = true
			sh.FileIDs = append(sh.FileIDs, id)
		}
	}
	return nil
}

func (a *app) handleShareCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		linkOptions
		FileIDs []string `json:"fileIds"`
	}
	if !readJSON(w, r, listBody, &in) {
		return
	}
	if len(in.FileIDs) == 0 {
		writeError(w, http.StatusBadRequest, "Please select at least one file.")
		return
	}
	hash, ok := in.prepare(w, r, nil)
	if !ok {
		return
	}
	sh := share{ID: randomID(), Title: in.Title, PasswordHash: hash, CreatedAt: time.Now().UTC(), ExpiresAt: in.ExpiresAt}
	err := a.store.update(func(s *state) error {
		if err := sh.setFiles(s, in.FileIDs); err != nil {
			return err
		}
		s.Shares = append(s.Shares, sh)
		return nil
	})
	if errors.Is(err, errFileGone) {
		writeError(w, http.StatusConflict, "One of the files no longer exists.")
		return
	}
	if err != nil {
		writeDiskError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewShare(sh))
}

func (a *app) handleShareUpdate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		linkChanges
		FileIDs []string `json:"fileIds"` // left out: the files stay
	}
	if !readChanges(w, r, listBody, &in, "title", "expiresAt") {
		return
	}
	if in.FileIDs != nil && len(in.FileIDs) == 0 {
		writeError(w, http.StatusBadRequest, "Please select at least one file.")
		return
	}
	id := r.PathValue("id")
	old, ok := a.store.snapshot().share(id)
	if !ok {
		writeError(w, http.StatusNotFound, "This link no longer exists.")
		return
	}
	hash, ok := in.prepare(w, r, old.ExpiresAt)
	if !ok {
		return
	}
	err := a.store.update(func(s *state) error {
		for i := range s.Shares {
			if sh := &s.Shares[i]; sh.ID == id {
				sh.Title, sh.ExpiresAt = in.Title, in.ExpiresAt
				sh.PasswordHash = in.newHash(hash, sh.PasswordHash)
				if in.FileIDs != nil {
					return sh.setFiles(s, in.FileIDs)
				}
				return nil
			}
		}
		return errNotFound
	})
	if errors.Is(err, errFileGone) {
		writeError(w, http.StatusConflict, "One of the files no longer exists.")
		return
	}
	answerLinkUpdate(w, err)
}

func (a *app) handleShareDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.store.update(func(s *state) error {
		for i, sh := range s.Shares {
			if sh.ID == id {
				s.Shares = append(s.Shares[:i], s.Shares[i+1:]...)
				return nil
			}
		}
		return errNotFound
	})
	if err != nil && !errors.Is(err, errNotFound) {
		writeDiskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type sharePage struct {
	ID        string
	Title     string
	Files     []*fileView
	Total     int64
	Available int
	ExpiresAt *time.Time
}

// findShare answers the same for unknown and expired links, so nobody learns
// which links once existed.
func (a *app) findShare(w http.ResponseWriter, r *http.Request) (*state, share, bool) {
	s := a.store.snapshot()
	sh, ok := s.share(r.PathValue("share"))
	if !ok || sh.expired(time.Now()) {
		a.renderUnavailable(w, r)
		return nil, share{}, false
	}
	return s, sh, true
}

func (a *app) renderUnavailable(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, http.StatusNotFound, "unavailable.html", nil)
}

func (a *app) handleSharePage(w http.ResponseWriter, r *http.Request) {
	s, sh, ok := a.findShare(w, r)
	if !ok {
		return
	}
	if !a.unlocked(r, sh.gate()) {
		// Title and files stay hidden until the password is right.
		a.renderGate(w, r, http.StatusOK, sh.gate(), "")
		return
	}
	page := sharePage{ID: sh.ID, Title: sh.Title, ExpiresAt: sh.ExpiresAt, Files: a.shareViews(s, sh)}
	for _, f := range page.Files {
		if !f.Missing {
			page.Total += f.Size
			page.Available++
		}
	}
	a.render(w, r, http.StatusOK, "share.html", page)
}

func (a *app) handleShareUnlock(w http.ResponseWriter, r *http.Request) {
	if _, sh, ok := a.findShare(w, r); ok {
		a.unlock(w, r, sh.gate())
	}
}

func (s share) gate() gate { return gate{ID: s.ID, Hash: s.PasswordHash, Path: "/s/" + s.ID} }

// openShare is findShare for downloads: a locked share leads to its page.
func (a *app) openShare(w http.ResponseWriter, r *http.Request) (*state, share, bool) {
	s, sh, ok := a.findShare(w, r)
	if ok && !a.unlocked(r, sh.gate()) {
		http.Redirect(w, r, "/s/"+sh.ID, http.StatusSeeOther)
		return nil, share{}, false
	}
	return s, sh, ok
}

func (a *app) handleShareFile(w http.ResponseWriter, r *http.Request) {
	s, sh, ok := a.openShare(w, r)
	if !ok {
		return
	}
	for _, id := range sh.FileIDs {
		if id != r.PathValue("file") {
			continue
		}
		f, ok := s.file(id)
		if !ok {
			break
		}
		if rng := r.Header.Get("Range"); r.Method == http.MethodGet && (rng == "" || strings.HasPrefix(rng, "bytes=0-")) {
			a.countDownload(sh.ID)
		}
		if !a.serveFile(w, r, f) {
			break
		}
		return
	}
	a.renderUnavailable(w, r)
}

// serveFile sends a file as a download. It reports false, with nothing sent
// yet, if the file is gone from the disk.
func (a *app) serveFile(w http.ResponseWriter, r *http.Request, f file) bool {
	h, info, err := a.openFile(f)
	if err != nil {
		log.Printf("File %q: %v", f.DiskName, err)
		return false
	}
	defer h.Close()
	attachment(w, f.downloadName(), "application/octet-stream")
	http.ServeContent(newIdleWriter(w), r, "", info.ModTime(), h)
	return true
}

func (a *app) handleShareZip(w http.ResponseWriter, r *http.Request) {
	s, sh, ok := a.openShare(w, r)
	if !ok {
		return
	}
	name := "EagleShare"
	if sh.Title != "" {
		name = sh.Title
	}
	if r.Method == http.MethodGet {
		a.countDownload(sh.ID)
	}
	a.serveZip(w, r, name, sh.FileIDs, func(id string) (file, bool) {
		// A long download must not deliver what the admin has taken back.
		current, ok := a.store.snapshot().share(sh.ID)
		if !ok || current.PasswordHash != sh.PasswordHash {
			panic(http.ErrAbortHandler)
		}
		if !slices.Contains(current.FileIDs, id) {
			return file{}, false
		}
		return s.file(id)
	})
}

// serveZip asks find for each file only when its turn comes, and leaves out
// those it does not return.
func (a *app) serveZip(w http.ResponseWriter, r *http.Request, name string, ids []string, find func(id string) (file, bool)) {
	attachment(w, cleanName(name+".zip"), "application/zip")
	if r.Method == http.MethodHead {
		return
	}
	z := zip.NewWriter(newIdleWriter(w))
	used := map[string]bool{}
	for _, id := range ids {
		f, ok := find(id)
		if !ok {
			continue
		}
		if err := a.addToZip(z, f, used); err != nil {
			log.Printf("ZIP with %q aborted: %v", f.DiskName, err)
			// Cut the connection, so the browser reports a failed download
			// instead of leaving a broken archive that looks complete.
			panic(http.ErrAbortHandler)
		}
	}
	if err := z.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (a *app) addToZip(z *zip.Writer, f file, used map[string]bool) error {
	h, info, err := a.openFile(f)
	if err != nil {
		log.Printf("File %q is missing from the ZIP: %v", f.DiskName, err)
		return nil // the page already shows it as unavailable
	}
	defer h.Close()
	name := f.downloadName()
	for n := 2; used[strings.ToLower(name)]; n++ {
		name = numbered(f.downloadName(), n)
	}
	used[strings.ToLower(name)] = true
	// Stored without compression: most shared files are compressed already.
	entry, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: info.ModTime()})
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, h)
	return err
}

func attachment(w http.ResponseWriter, name, contentType string) {
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Content-Type", contentType)
}

// Downloads are counted in memory and saved now and then, so that visitors
// cannot make the server write to the disk with every request.
func (a *app) countDownload(shareID string) {
	a.downloadsMu.Lock()
	defer a.downloadsMu.Unlock()
	a.downloads[shareID]++
}

func (a *app) unsavedDownloads(shareID string) int64 {
	a.downloadsMu.Lock()
	defer a.downloadsMu.Unlock()
	return a.downloads[shareID]
}

func (a *app) flushDownloads() {
	a.downloadsMu.Lock()
	defer a.downloadsMu.Unlock()
	if len(a.downloads) == 0 {
		return
	}
	err := a.store.update(func(s *state) error {
		for i := range s.Shares {
			s.Shares[i].Downloads += a.downloads[s.Shares[i].ID]
		}
		return nil
	})
	if err != nil {
		log.Printf("Downloads not counted: %v", err)
		return
	}
	clear(a.downloads)
}

// idleWriter ends a download whose receiver stopped reading, without limiting
// how long a slow but steady download may take.
type idleWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func newIdleWriter(w http.ResponseWriter) idleWriter {
	return idleWriter{w, http.NewResponseController(w)}
}

func (i idleWriter) Write(p []byte) (int, error) {
	i.rc.SetWriteDeadline(time.Now().Add(downloadIdle))
	return i.ResponseWriter.Write(p)
}
