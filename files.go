package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	partsDir       = ".eagleshare-uploads" // unfinished uploads, inside the upload folder
	maxChunk       = 64 << 20
	maxNameBytes   = 200
	uploadIdleTime = 24 * time.Hour
	chunkReadIdle  = time.Minute
	slowStorage    = 2 * time.Second
	maxUploads     = 100
)

// upload is a file that arrives in chunks, so that big files survive a dropped
// connection and pass proxies that limit the size of a request.
type upload struct {
	mu     sync.Mutex
	name   string
	size   int64
	offset int64
	link   string // the upload link of a visitor, empty for the admin
	path   string
	used   time.Time // when data last arrived
	done   bool

	created   chan struct{} // closed once the file exists or createErr is set
	createErr error

	// Readable without the lock:
	arrived   atomic.Int64 // same as offset
	cancelled atomic.Bool  // whoever holds the lock removes it when done
}

var reservedNames = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|com[0-9¹²³]|lpt[0-9¹²³])\s*(\.|$)`)

// isInvisible reports characters that have no place in a name. Bidi controls
// can even disguise a file extension.
func isInvisible(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || strings.ContainsRune("\u200b\u2028\u2029\ufeff", r)
}

// cleanName turns whatever the browser sent into a file name that is valid on
// Windows and Linux and cannot leave the upload folder.
func cleanName(raw string) string {
	raw = strings.ToValidUTF8(raw, "_")
	raw = raw[strings.LastIndexAny(raw, `/\`)+1:]
	name := strings.Map(func(r rune) rune {
		switch {
		case isInvisible(r):
			return -1
		case strings.ContainsRune(`<>:"|?*`, r):
			return '_'
		}
		return r
	}, raw)
	name = strings.TrimRight(strings.TrimSpace(name), ". ")
	if len(name) > maxNameBytes {
		ext := filepath.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		cut := maxNameBytes - len(ext)
		for !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = strings.TrimRight(name[:cut], ". ") + ext
	}
	if name == "" {
		return "file"
	}
	if reservedNames.MatchString(name) || strings.HasPrefix(strings.ToLower(name), ".eagleshare") {
		name = "_" + name
	}
	return name
}

// numbered returns "photo (2).jpg" for ("photo.jpg", 2).
func numbered(name string, n int) string {
	if n < 2 {
		return name
	}
	ext := filepath.Ext(name)
	if ext == name {
		ext = ""
	}
	return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
}

func (a *app) diskPath(f file) string {
	return filepath.Join(a.cfg.UploadDir, filepath.Base(f.DiskName))
}

// diskSlots bounds how many reads wait for the disk at the same time. Each one
// occupies a thread, and on a slow disk or network drive they would add up.
var diskSlots = make(chan struct{}, 32)

// slowFile does not embed the file: io.Copy would find its WriteTo method and
// read past the slots.
type slowFile struct{ f *os.File }

func (f slowFile) Close() error                                 { return f.f.Close() }
func (f slowFile) Seek(offset int64, whence int) (int64, error) { return f.f.Seek(offset, whence) }

func (f slowFile) Read(p []byte) (int, error) {
	diskSlots <- struct{}{}
	defer func() { <-diskSlots }()
	return f.f.Read(p)
}

func lstat(path string) (os.FileInfo, error) {
	diskSlots <- struct{}{}
	defer func() { <-diskSlots }()
	return os.Lstat(path)
}

// openFile opens an uploaded file and refuses anything but a regular file, in
// case something else was put in its place on the host.
func (a *app) openFile(f file) (*slowFile, os.FileInfo, error) {
	path := a.diskPath(f)
	info, err := lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("not a regular file")
	}
	diskSlots <- struct{}{}
	defer func() { <-diskSlots }()
	h, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return &slowFile{h}, info, nil
}

func (a *app) handleUploadCreate(w http.ResponseWriter, r *http.Request) {
	a.createUpload(w, r, "")
}

// createUpload starts an upload of the admin or, with a link, of a visitor.
func (a *app) createUpload(w http.ResponseWriter, r *http.Request, link string) {
	var in struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if !readJSON(w, r, smallBody, &in) {
		return
	}
	if in.Size < 0 {
		writeError(w, http.StatusBadRequest, "Invalid file size.")
		return
	}
	if limit := a.cfg.MaxFileSize; limit > 0 && in.Size > limit {
		writeError(w, http.StatusRequestEntityTooLarge, "The file is too large for the limit set on this server.")
		return
	}
	id := randomID()
	u := &upload{name: cleanName(in.Name), size: in.Size, link: link, path: filepath.Join(a.cfg.UploadDir, partsDir, id), used: time.Now(), created: make(chan struct{})}
	a.uploadsMu.Lock()
	defer a.uploadsMu.Unlock()
	if len(a.uploads) >= maxUploads {
		writeError(w, http.StatusTooManyRequests, "Too many unfinished uploads.")
		return
	}
	if link != "" && !a.admitVisitor(w, link, in.Size) {
		return
	}
	a.uploads[id] = u
	// The browser can start sending while a slow disk is still busy with this.
	go a.createPart(u)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (a *app) createPart(u *upload) {
	diskSlots <- struct{}{}
	stop := timeStorage("creating a file")
	err := os.MkdirAll(filepath.Dir(u.path), 0o700)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(u.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640); err == nil {
			f.Close()
		}
	}
	stop()
	<-diskSlots
	u.createErr = err
	close(u.created)
	if u.cancelled.Load() { // the cleanup skipped it until now
		a.dropCancelledUploads()
	}
}

// findUpload only finds uploads through the link they belong to, and those of
// the admin only through the admin's addresses, which have no link.
func (a *app) findUpload(w http.ResponseWriter, r *http.Request) *upload {
	a.uploadsMu.Lock()
	u := a.uploads[r.PathValue("id")]
	a.uploadsMu.Unlock()
	if u == nil || u.link != r.PathValue("link") {
		writeError(w, http.StatusNotFound, "This upload no longer exists.")
		return nil
	}
	return u
}

// lockUpload finds an upload and claims it. The caller must release it.
func (a *app) lockUpload(w http.ResponseWriter, r *http.Request) *upload {
	u := a.findUpload(w, r)
	if u == nil {
		return nil
	}
	if !u.mu.TryLock() {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusConflict, "The upload is busy right now.")
		return nil
	}
	// The regular cleanup skips uploads that are busy, so constant empty requests
	// would keep one alive.
	if u.link != "" && time.Since(u.used) > visitorIdleTime {
		u.cancelled.Store(true)
	}
	if u.done || u.cancelled.Load() {
		a.release(u)
		writeError(w, http.StatusNotFound, "This upload no longer exists.")
		return nil
	}
	<-u.created
	if u.createErr != nil {
		u.cancelled.Store(true)
		a.release(u)
		writeDiskError(w, u.createErr)
		return nil
	}
	return u
}

func (a *app) release(u *upload) {
	u.mu.Unlock()
	if u.cancelled.Load() {
		a.dropCancelledUploads()
	}
}

func (a *app) forgetUpload(id string) {
	a.uploadsMu.Lock()
	defer a.uploadsMu.Unlock()
	delete(a.uploads, id)
}

func (a *app) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	if u := a.lockUpload(w, r); u != nil {
		defer a.release(u)
		writeJSON(w, http.StatusOK, map[string]any{"offset": u.offset})
	}
}

// idleReader ends a request whose body stops arriving.
type idleReader struct {
	r  io.Reader
	rc *http.ResponseController
}

func (i idleReader) Read(p []byte) (int, error) {
	i.rc.SetReadDeadline(time.Now().Add(chunkReadIdle))
	return i.r.Read(p)
}

func (a *app) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	u := a.lockUpload(w, r)
	if u == nil {
		return
	}
	defer a.release(u)
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset != u.offset {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Wrong position.", "offset": u.offset})
		return
	}
	f, err := os.OpenFile(u.path, os.O_WRONLY, 0)
	if err != nil {
		writeDiskError(w, err)
		return
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		writeDiskError(w, err)
		return
	}
	rc := http.NewResponseController(w)
	body := http.MaxBytesReader(w, r.Body, min(maxChunk, u.size-u.offset))
	n, err := io.Copy(f, idleReader{body, rc})
	u.arrived.Add(n)
	u.offset += n // what arrived stays, the browser continues from there
	if n > 0 {
		u.used = time.Now()
	}
	rc.SetWriteDeadline(time.Now().Add(time.Minute))
	var tooBig *http.MaxBytesError
	var pathErr *os.PathError
	switch {
	case errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, "More data arrived than announced.")
	case errors.As(err, &pathErr):
		writeDiskError(w, err)
	case err != nil:
		writeError(w, http.StatusBadRequest, "The transfer was interrupted.")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"offset": u.offset})
	}
}

func (a *app) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	u := a.lockUpload(w, r)
	if u == nil {
		return
	}
	defer a.release(u)
	if u.offset != u.size {
		writeError(w, http.StatusConflict, "The file is not complete yet.")
		return
	}
	defer timeStorage("saving a file")()
	if err := syncFile(u.path); err != nil {
		writeDiskError(w, err)
		return
	}
	f := file{ID: randomID(), Name: u.name, Size: u.size, CreatedAt: time.Now().UTC()}
	diskName := u.name
	if u.link != "" {
		diskName = harmlessName(diskName)
	}
	// The store lock also makes sure two uploads never pick the same name.
	err := a.store.update(func(s *state) error {
		if u.link != "" {
			if err := s.receive(u.link, &f); err != nil {
				return err
			}
		}
		// Known names are skipped without asking the disk, which may be slow.
		// Windows does not tell upper from lower case.
		taken := make(map[string]bool, len(s.Files))
		for _, other := range slices.Concat(s.Files, s.Trash) {
			taken[strings.ToLower(other.DiskName)] = true
		}
		for n := 1; ; n++ {
			f.DiskName = numbered(diskName, n)
			if taken[strings.ToLower(f.DiskName)] {
				continue
			}
			_, err := os.Lstat(a.diskPath(f))
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
		}
		if err := os.Rename(u.path, a.diskPath(f)); err != nil {
			return err
		}
		s.Files = append(s.Files, f)
		return nil
	})
	if err != nil {
		// If only saving the metadata failed, move the file back for a retry.
		if _, statErr := os.Lstat(u.path); errors.Is(statErr, os.ErrNotExist) && f.DiskName != "" {
			os.Rename(a.diskPath(f), u.path)
		}
		if errors.Is(err, errLinkFull) {
			writeError(w, http.StatusForbidden, "This link does not accept any more files.")
			return
		}
		if errors.Is(err, errNotFound) {
			writeError(w, http.StatusNotFound, "This link is not available")
			return
		}
		writeDiskError(w, err)
		return
	}
	u.done = true
	a.forgetUpload(r.PathValue("id"))
	if u.link != "" {
		a.finishVisitorUpload(w, r, f)
		return
	}
	writeJSON(w, http.StatusCreated, a.fileView(f))
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (a *app) handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	u := a.findUpload(w, r)
	if u == nil {
		return
	}
	u.cancelled.Store(true)
	a.dropCancelledUploads()
	w.WriteHeader(http.StatusNoContent)
}

// dropStaleUploads removes uploads nobody continued.
func (a *app) dropStaleUploads(maxIdle time.Duration) {
	a.dropUploads(func(u *upload) bool { return time.Since(u.used) > maxIdle })
}

func (a *app) dropCancelledUploads() {
	a.dropUploads(func(u *upload) bool { return u.cancelled.Load() })
}

// dropUploads removes the matching uploads, except those receiving data or
// still being created.
func (a *app) dropUploads(match func(*upload) bool) {
	a.uploadsMu.Lock()
	defer a.uploadsMu.Unlock()
	for id, u := range a.uploads {
		if !u.mu.TryLock() {
			continue
		}
		if match(u) && isClosed(u.created) {
			u.done = true
			os.Remove(u.path)
			delete(a.uploads, id)
		}
		u.mu.Unlock()
	}
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (a *app) handleFilePublish(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Public bool `json:"public"`
	}
	if !readJSON(w, r, smallBody, &in) {
		return
	}
	err := a.store.update(func(s *state) error {
		for i := range s.Files {
			if s.Files[i].ID == r.PathValue("id") {
				s.Files[i].Public = in.Public
				return nil
			}
		}
		return errNotFound
	})
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "This file no longer exists.")
		return
	}
	if err != nil {
		writeDiskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleFilesDelete takes files off all lists and links at once. The disk may be
// slow, so removing them from it happens in the background. Files that no
// longer exist need nothing more, so a repeated request succeeds as well.
func (a *app) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FileIDs []string `json:"fileIds"`
	}
	if !readJSON(w, r, listBody, &in) {
		return
	}
	ids := map[string]bool{}
	for _, id := range in.FileIDs {
		ids[id] = true
	}
	if err := a.store.update(func(s *state) error {
		s.removeFiles(ids)
		return nil
	}); err != nil {
		writeDiskError(w, err)
		return
	}
	go a.emptyTrash()
	w.WriteHeader(http.StatusNoContent)
}

// removeFiles also takes the files out of the links, and removes links that
// have none left.
func (s *state) removeFiles(ids map[string]bool) {
	s.Files = slices.DeleteFunc(s.Files, func(f file) bool {
		if ids[f.ID] {
			s.Trash = append(s.Trash, f)
		}
		return ids[f.ID]
	})
	for i := range s.Shares {
		s.Shares[i].FileIDs = slices.DeleteFunc(s.Shares[i].FileIDs, func(id string) bool { return ids[id] })
	}
	s.Shares = slices.DeleteFunc(s.Shares, func(sh share) bool { return len(sh.FileIDs) == 0 })
}

// emptyTrash removes deleted files from the disk. One that cannot be removed
// returns to the admin's list, because it still exists. New files stay clear of
// the names in the trash, so none of them can be hit.
func (a *app) emptyTrash() {
	a.trashMu.Lock()
	defer a.trashMu.Unlock()
	for {
		trash := a.store.snapshot().Trash
		if len(trash) == 0 {
			return
		}
		done, failed := map[string]bool{}, map[string]bool{}
		for _, f := range trash {
			stop := timeStorage("deleting a file")
			err := os.Remove(a.diskPath(f))
			stop()
			done[f.ID] = true
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("Could not delete %q: %v", f.DiskName, err)
				failed[f.ID] = true
			}
		}
		if err := a.store.update(func(s *state) error {
			s.Trash = slices.DeleteFunc(s.Trash, func(f file) bool {
				if failed[f.ID] {
					f.Public, f.DeleteFailed = false, true
					s.Files = append(s.Files, f)
				}
				return done[f.ID]
			})
			return nil
		}); err != nil {
			log.Printf("Storage error: %v", err) // the next start tries again
			return
		}
	}
}

// timeStorage reports accesses that keep people waiting. The log then shows
// whether the storage is slow or the way to the server.
func timeStorage(what string) (stop func()) {
	start := time.Now()
	return func() {
		if d := time.Since(start); d > slowStorage {
			log.Printf("NOTE: The storage is slow: %s took %.1f seconds. "+
				"Possible reasons are a drive that was asleep, a network drive or a virus scanner.", what, d.Seconds())
		}
	}
}

func writeDiskError(w http.ResponseWriter, err error) {
	log.Printf("Storage error: %v", err)
	if isDiskFull(err) {
		writeError(w, http.StatusInsufficientStorage, "The server has run out of disk space.")
		return
	}
	writeError(w, http.StatusInternalServerError, "The server could not access its storage. See the container log for details.")
}
