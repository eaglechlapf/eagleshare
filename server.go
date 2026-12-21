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
	"sort"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

var errNotFound = errors.New("nicht gefunden")

const (
	adminCookie  = "eagleshare_admin"
	deviceCookie = "eagleshare_device"
)

type app struct {
	cfg       config
	store     *store
	templates *template.Template
	sessions  *sessions
	unlockKey []byte

	assetVersion string

	loginLimit *limiter
	loginTotal *limiter
	shareLimit *limiter

	uploadsMu sync.Mutex
	uploads   map[string]*upload

	downloadsMu sync.Mutex
	downloads   map[string]int64 // counted, but not saved yet

	proxyHint sync.Once
}

func newApp(cfg config, st *store) (*app, error) {
	version, err := assetVersion()
	if err != nil {
		return nil, err
	}
	asset := func(name string) string { return "/static/" + version + "/" + name }
	tpl, err := template.New("").Funcs(template.FuncMap{"asset": asset, "size": formatSize, "date": formatDate}).ParseFS(webFS, "web/templates/*.html")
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
	save := time.NewTicker(30 * time.Second)
	defer save.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-save.C:
			a.flushDownloads()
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

	mux.Handle("POST /api/login", requireHeader(http.HandlerFunc(a.handleLogin)))
	admin := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, requireHeader(a.requireAdmin(h)))
	}
	admin("POST /api/logout", a.handleLogout)
	admin("GET /api/state", a.handleState)
	admin("POST /api/uploads", a.handleUploadCreate)
	admin("GET /api/uploads/{id}", a.handleUploadStatus)
	admin("PUT /api/uploads/{id}", a.handleUploadChunk)
	admin("POST /api/uploads/{id}/complete", a.handleUploadComplete)
	admin("DELETE /api/uploads/{id}", a.handleUploadCancel)
	admin("POST /api/files/move", a.handleFilesMove)
	admin("POST /api/folders", a.handleFolderCreate)
	admin("PUT /api/folders/{id}", a.handleFolderRename)
	admin("DELETE /api/folders/{id}", a.handleFolderDelete)
	admin("PUT /api/files/{id}", a.handleFilePublish)
	admin("DELETE /api/files/{id}", a.handleFileDelete)
	admin("POST /api/shares", a.handleShareCreate)
	admin("DELETE /api/shares/{id}", a.handleShareDelete)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { a.renderUnavailable(w) })
	return a.securityHeaders(mux)
}

// requireHeader blocks cross-site requests: another website cannot send a
// custom header here without a CORS permission, which is never given.
func requireHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-EagleShare") == "" {
			writeError(w, http.StatusForbidden, "Anfrage abgelehnt.")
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
			writeError(w, http.StatusUnauthorized, "Bitte neu anmelden.")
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
		a.renderUnavailable(w)
	}
}

func (a *app) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if a.isAdmin(r) {
		a.render(w, http.StatusOK, "admin.html", nil)
		return
	}
	a.render(w, http.StatusOK, "login.html", nil)
}

func (a *app) handleLogin(w http.ResponseWriter, r *http.Request) {
	key, ok := a.allowLogin(r)
	if !ok {
		log.Printf("Anmeldung gesperrt nach zu vielen Versuchen: %s", key)
		w.Header().Set("Retry-After", "300")
		writeError(w, http.StatusTooManyRequests, "Zu viele Versuche. Bitte in 5 Minuten noch einmal probieren.")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !equalSecret(in.Password, a.cfg.AdminPassword) {
		log.Printf("Fehlgeschlagene Anmeldung von %s", key)
		writeError(w, http.StatusUnauthorized, "Das Passwort stimmt nicht.")
		return
	}
	a.loginLimit.clear(key)
	log.Printf("Admin angemeldet: %s", key)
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
	Missing   bool      `json:"missing"` // removed from the folder on the host
	FolderID  string    `json:"folderId"`
	Folder    string    `json:"-"` // name, only filled in for search results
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

func (a *app) fileView(f file) fileView {
	info, err := lstat(a.diskPath(f))
	return fileView{
		ID: f.ID, Name: f.Name, DiskName: f.DiskName, Size: f.Size, CreatedAt: f.CreatedAt,
		Public: f.Public, Missing: err != nil || !info.Mode().IsRegular(), FolderID: f.FolderID,
	}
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
	newestFirst(files)
	sort.SliceStable(shares, func(i, j int) bool { return shares[i].CreatedAt.After(shares[j].CreatedAt) })
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "shares": shares, "folders": append([]folder{}, s.Folders...), "baseUrl": a.cfg.BaseURL, "maxFileSize": a.cfg.MaxFileSize})
}

func (a *app) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.templates.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("Seite %s: %v", name, err)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "Die Anfrage war ungültig.")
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
