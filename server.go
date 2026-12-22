package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

var errNotFound = errors.New("not found")

const (
	adminCookie  = "eagleshare_admin"
	deviceCookie = "eagleshare_device"
)

type app struct {
	cfg       config
	store     *store
	templates map[string]*template.Template // by language
	sessions  *sessions
	unlockKey []byte

	assetVersion string

	loginLimit *limiter
	loginTotal *limiter
	shareLimit *limiter

	trashMu sync.Mutex // held while deleted files are removed from the disk

	uploadsMu sync.Mutex
	uploads   map[string]*upload

	downloadsMu sync.Mutex
	downloads   map[string]int64 // counted, but not saved yet

	proxyHint sync.Once

	lists fileLists
	zips  zips

	stopping <-chan struct{} // closed when the service shuts down

	freeSpace func() (int64, bool) // on the disk with the upload folder
}

func newApp(cfg config, st *store) (*app, error) {
	version, err := assetVersion()
	if err != nil {
		return nil, err
	}
	tpl, err := parseTemplates(version)
	if err != nil {
		return nil, err
	}
	// Uploads do not survive a restart, so neither should their leftovers.
	if err := os.RemoveAll(filepath.Join(cfg.UploadDir, partsDir)); err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	rand.Read(key)
	if len(st.snapshot().DeviceKey) == 0 {
		deviceKey := make([]byte, 32)
		rand.Read(deviceKey)
		if err := st.update(func(s *state) error { s.DeviceKey = deviceKey; return nil }); err != nil {
			return nil, err
		}
	}
	return &app{
		cfg: cfg, store: st, templates: tpl, assetVersion: version, unlockKey: key,
		sessions:   &sessions{m: map[[32]byte]time.Time{}},
		loginLimit: newLimiter(10, 5*time.Minute),
		loginTotal: newLimiter(200, 5*time.Minute),
		shareLimit: newLimiter(10, 5*time.Minute),
		uploads:    map[string]*upload{},
		downloads:  map[string]int64{},
		lists:      fileLists{m: map[string]*fileList{}},
		zips:       zips{m: map[string]zipOrder{}},
		freeSpace:  func() (int64, bool) { return freeDiskSpace(cfg.UploadDir) },
	}, nil
}

// assetVersion identifies the content of all styles and scripts. It is part of
// their address, so a new version of a page never meets an old style sheet that
// a browser or a proxy has kept, even if the proxy ignores Cache-Control.
func assetVersion() (string, error) {
	files, err := fs.Glob(webFS, "web/static/*")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, name := range files {
		b, err := webFS.ReadFile(name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s %d\n", name, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

func (a *app) cleanupLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	go a.emptyTrash() // what the last run did not get to
	save := time.NewTicker(30 * time.Second)
	defer save.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-save.C:
			a.flushDownloads()
			a.dropStaleVisitorUploads()
			a.dropOldLists()
		case <-t.C:
			a.dropStaleUploads(uploadIdleTime)
		}
	}
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	static, err := fs.Sub(webFS, "web/static")
	if err != nil {
		panic(err)
	}
	mux.HandleFunc("GET /static/{version}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("version") != a.assetVersion {
			// Answering with the current file would let a proxy keep it under
			// the address of another version.
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFileFS(w, r, static, r.PathValue("name"))
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /{$}", a.handleHome)
	mux.HandleFunc("GET /folder/{folder}", a.handlePublicFolder)
	mux.HandleFunc("GET /public/{file}", a.handlePublicFile)
	mux.HandleFunc("GET /admin", a.handleAdmin)

	mux.HandleFunc("GET /s/{share}", a.handleSharePage)
	mux.HandleFunc("POST /s/{share}", a.handleShareUnlock)
	mux.HandleFunc("GET /s/{share}/file/{file}", a.handleShareFile)
	mux.HandleFunc("GET /s/{share}/zip", a.handleShareZip)

	mux.HandleFunc("GET /u/{link}", a.handleUploadPage)
	mux.HandleFunc("POST /u/{link}", a.handleUploadPageUnlock)
	mux.Handle("POST /u/{link}/files", a.visitor(a.handleVisitorUploadCreate))
	mux.Handle("GET /u/{link}/files/{id}", a.visitor(a.handleUploadStatus))
	mux.Handle("PUT /u/{link}/files/{id}", a.visitor(a.handleUploadChunk))
	mux.Handle("POST /u/{link}/files/{id}/complete", a.visitor(a.handleUploadComplete))
	mux.Handle("DELETE /u/{link}/files/{id}", a.visitor(a.handleUploadCancel))

	mux.Handle("POST /api/login", requireHeader(http.HandlerFunc(a.handleLogin)))
	admin := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, requireHeader(a.requireAdmin(h)))
	}
	admin("POST /api/logout", a.handleLogout)
	admin("GET /api/state", a.handleState)
	mux.Handle("GET /api/files/{id}/download", ownPage(a.requireAdmin(http.HandlerFunc(a.handleFileDownload)).ServeHTTP))
	admin("POST /api/zips", a.handleZipCreate)
	mux.Handle("GET /api/zips/{id}", ownPage(a.requireAdmin(http.HandlerFunc(a.handleZipDownload)).ServeHTTP))
	admin("GET /api/changes", a.handleChanges)
	admin("POST /api/uploads", a.handleUploadCreate)
	admin("GET /api/uploads/{id}", a.handleUploadStatus)
	admin("PUT /api/uploads/{id}", a.handleUploadChunk)
	admin("POST /api/uploads/{id}/complete", a.handleUploadComplete)
	admin("DELETE /api/uploads/{id}", a.handleUploadCancel)
	admin("POST /api/files/move", a.handleFilesMove)
	admin("POST /api/files/delete", a.handleFilesDelete)
	admin("POST /api/folders", a.handleFolderCreate)
	admin("PUT /api/folders/{id}", a.handleFolderRename)
	admin("DELETE /api/folders/{id}", a.handleFolderDelete)
	admin("PUT /api/files/{id}", a.handleFilePublish)
	admin("POST /api/shares", a.handleShareCreate)
	admin("PUT /api/shares/{id}", a.handleShareUpdate)
	admin("DELETE /api/shares/{id}", a.handleShareDelete)
	admin("POST /api/upload-links", a.handleUploadLinkCreate)
	admin("PUT /api/upload-links/{id}", a.handleUploadLinkUpdate)
	admin("DELETE /api/upload-links/{id}", a.handleUploadLinkDelete)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { a.renderUnavailable(w, r) })
	return a.securityHeaders(mux)
}

// requireHeader blocks cross-site requests: another website cannot send a
// custom header here without a CORS permission, which is never given.
func requireHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-EagleShare") == "" {
			writeError(w, http.StatusForbidden, "Request refused.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *app) isAdmin(r *http.Request) bool {
	c, err := r.Cookie(adminCookie)
	return err == nil && a.sessions.valid(c.Value)
}

func (a *app) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.isAdmin(r) {
			writeError(w, http.StatusUnauthorized, "Please sign in again.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newestFirst(files []fileView) {
	sort.SliceStable(files, func(i, j int) bool { return files[i].CreatedAt.After(files[j].CreatedAt) })
}

func (a *app) handlePublicFile(w http.ResponseWriter, r *http.Request) {
	f, ok := a.store.snapshot().file(r.PathValue("file"))
	if !ok || !f.Public || !a.serveFile(w, r, f) {
		a.renderUnavailable(w, r)
	}
}

func (a *app) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if a.isAdmin(r) {
		a.render(w, r, http.StatusOK, "admin.html", a.cfg.MaxFileSize)
		return
	}
	a.render(w, r, http.StatusOK, "login.html", nil)
}

func (a *app) handleLogin(w http.ResponseWriter, r *http.Request) {
	key, ok := a.allowLogin(r)
	if !ok {
		log.Printf("Sign-in blocked after too many attempts: %s", key)
		w.Header().Set("Retry-After", "300")
		writeError(w, http.StatusTooManyRequests, "Too many attempts. Please try again in 5 minutes.")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, smallBody, &in) {
		return
	}
	if !equalSecret(in.Password, a.cfg.AdminPassword) {
		log.Printf("Failed sign-in from %s", key)
		writeError(w, http.StatusUnauthorized, "Wrong password.")
		return
	}
	a.loginLimit.clear(key)
	log.Printf("Admin signed in: %s", key)
	a.setCookie(w, r, deviceCookie, a.deviceToken(randomID()), "/api/login", http.SameSiteStrictMode, deviceLifetime)
	a.setCookie(w, r, adminCookie, a.sessions.create(), "/", http.SameSiteStrictMode, sessionLifetime)
	w.WriteHeader(http.StatusNoContent)
}

func (a *app) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(adminCookie); err == nil {
		a.sessions.remove(c.Value)
	}
	a.setCookie(w, r, adminCookie, "", "/", http.SameSiteStrictMode, 0)
	w.WriteHeader(http.StatusNoContent)
}

type fileView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	DiskName  string    `json:"diskName"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
	Public    bool      `json:"public"`
	Missing   bool      `json:"missing"`   // removed from the folder on the host
	Undeleted bool      `json:"undeleted"` // deleting it failed
	FolderID  string    `json:"folderId"`
	LinkID    string    `json:"linkId"` // set if a visitor sent it
	LinkTitle string    `json:"linkTitle"`
	Folder    string    `json:"-"` // name, only filled in on public pages
	search    string    // what the public search looks at
}

type shareView struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	FileIDs     []string   `json:"fileIds"`
	HasPassword bool       `json:"hasPassword"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	Expired     bool       `json:"expired"`
	CreatedAt   time.Time  `json:"createdAt"`
	Downloads   int64      `json:"downloads"`
}

// describe leaves open whether the file is still on the disk.
func describe(f file) fileView {
	return fileView{
		ID: f.ID, Name: f.Name, DiskName: f.DiskName, Size: f.Size, CreatedAt: f.CreatedAt,
		Public: f.Public, FolderID: f.FolderID, LinkID: f.LinkID, LinkTitle: f.LinkTitle, Undeleted: f.DeleteFailed,
	}
}

func (a *app) fileView(f file) fileView {
	v := describe(f)
	v.Missing = a.missing(f.DiskName)
	return v
}

func (a *app) missing(diskName string) bool {
	info, err := lstat(a.diskPath(file{DiskName: diskName}))
	return err != nil || !info.Mode().IsRegular()
}

func viewShare(s share) shareView {
	return shareView{s.ID, s.Title, s.FileIDs, s.PasswordHash != "", s.ExpiresAt, s.expired(time.Now()), s.CreatedAt, s.Downloads}
}

func (a *app) handleState(w http.ResponseWriter, r *http.Request) {
	s := a.store.snapshot()
	files, shares := make([]fileView, 0, len(s.Files)), make([]shareView, 0, len(s.Shares))
	for _, f := range s.Files {
		files = append(files, a.fileView(f))
	}
	for _, sh := range s.Shares {
		sh.Downloads += a.unsavedDownloads(sh.ID)
		shares = append(shares, viewShare(sh))
	}
	links := make([]uploadLinkView, 0, len(s.UploadLinks))
	for _, l := range slices.Backward(s.UploadLinks) {
		links = append(links, viewUploadLink(l))
	}
	newestFirst(files)
	sort.SliceStable(shares, func(i, j int) bool { return shares[i].CreatedAt.After(shares[j].CreatedAt) })
	writeJSON(w, http.StatusOK, map[string]any{"version": s.version, "files": files, "shares": shares, "uploadLinks": links, "folders": append([]folder{}, s.Folders...), "baseUrl": a.cfg.BaseURL, "maxFileSize": a.cfg.MaxFileSize})
}

const changesWait = 25 * time.Second // shorter than the time limits of proxies

// handleChanges answers as soon as the state is no longer the version the page
// knows, or after a while without a change. That way the admin page shows new
// files at once. Unlike a stream, this works behind any proxy.
func (a *app) handleChanges(w http.ResponseWriter, r *http.Request) {
	s := a.store.snapshot()
	if r.URL.Query().Get("version") == strconv.Itoa(s.version) {
		select {
		case <-s.replaced:
			s = a.store.snapshot()
		case <-time.After(changesWait):
		case <-a.stopping:
		case <-r.Context().Done():
			return
		}
		if !a.isAdmin(r) { // signed out meanwhile
			writeError(w, http.StatusUnauthorized, "Please sign in again.")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": s.version})
}

func (a *app) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	if a.switchLanguage(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Vary", "Accept-Language, Cookie")
	w.WriteHeader(status)
	if err := a.templates[language(r)].ExecuteTemplate(w, name, data); err != nil {
		log.Printf("Page %s: %v", name, err)
	}
}

// Request bodies are held in memory. Strangers may only send small ones, or
// many connections together would exhaust it.
const (
	smallBody = 16 << 10
	listBody  = 1 << 20 // for the admin's lists of files
)

// readChanges is readJSON for changing something that exists. A field that is
// left out would silently remove what it stands for, so all have to be there.
func readChanges(w http.ResponseWriter, r *http.Request, limit int64, dst any, fields ...string) bool {
	var raw json.RawMessage
	if !readJSON(w, r, limit, &raw) {
		return false
	}
	sent := map[string]json.RawMessage{}
	err := errors.Join(json.Unmarshal(raw, &sent), json.Unmarshal(raw, dst))
	for _, field := range fields {
		if _, ok := sent[field]; !ok {
			err = errors.New("missing " + field)
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "The request was invalid.")
		return false
	}
	return true
}

func readJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "The request was invalid.")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}
