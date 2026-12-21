package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxTitle         = 120
	maxSharePassword = 256
	downloadIdle     = 2 * time.Minute
)

func (a *app) handleShareCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title     string     `json:"title"`
		FileIDs   []string   `json:"fileIds"`
		Password  string     `json:"password"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	switch {
	case len(in.FileIDs) == 0:
		writeError(w, http.StatusBadRequest, "Bitte mindestens eine Datei auswählen.")
		return
	case utf8.RuneCountInString(in.Title) > maxTitle:
		writeError(w, http.StatusBadRequest, "Der Titel ist zu lang.")
		return
	case len(in.Password) > maxSharePassword:
		writeError(w, http.StatusBadRequest, "Das Passwort ist zu lang.")
		return
	case in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()):
		writeError(w, http.StatusBadRequest, "Das Ablaufdatum muss in der Zukunft liegen.")
		return
	}
	sh := share{ID: randomID(), Title: in.Title, CreatedAt: time.Now().UTC(), ExpiresAt: in.ExpiresAt}
	seen := map[string]bool{}
	for _, id := range in.FileIDs {
		if !seen[id] {
			seen[id] = true
			sh.FileIDs = append(sh.FileIDs, id)
		}
	}
	if in.Password != "" {
		hash, err := hashPassword(r.Context(), in.Password)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Das Passwort konnte nicht gespeichert werden.")
			return
		}
		sh.PasswordHash = hash
	}
	err := a.store.update(func(s *state) error {
		for _, id := range sh.FileIDs {
			if _, ok := s.file(id); !ok {
				return errNotFound
			}
		}
		s.Shares = append(s.Shares, sh)
		return nil
	})
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusConflict, "Eine der Dateien existiert nicht mehr.")
		return
	}
	if err != nil {
		writeDiskError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewShare(sh))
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
	Files     []fileView
	Total     int64
	Available int
	ExpiresAt *time.Time
	Error     string
}

// findShare answers the same for unknown and expired links, so nobody learns
// which links once existed.
func (a *app) findShare(w http.ResponseWriter, r *http.Request) (*state, share, bool) {
	s := a.store.snapshot()
	sh, ok := s.share(r.PathValue("share"))
	if !ok || sh.expired(time.Now()) {
		a.renderUnavailable(w)
		return nil, share{}, false
	}
	return s, sh, true
}

func (a *app) renderUnavailable(w http.ResponseWriter) {
	a.render(w, http.StatusNotFound, "unavailable.html", nil)
}

func (a *app) handleSharePage(w http.ResponseWriter, r *http.Request) {
	s, sh, ok := a.findShare(w, r)
	if !ok {
		return
	}
	if !a.unlocked(r, sh) {
		// Title and files stay hidden until the password is right.
		a.render(w, http.StatusOK, "password.html", sharePage{ID: sh.ID})
		return
	}
	page := sharePage{ID: sh.ID, Title: sh.Title, ExpiresAt: sh.ExpiresAt}
	for _, id := range sh.FileIDs {
		if f, ok := s.file(id); ok {
			v := a.fileView(f)
			if !v.Missing {
				page.Total += v.Size
				page.Available++
			}
			page.Files = append(page.Files, v)
		}
	}
	a.render(w, http.StatusOK, "share.html", page)
}

func (a *app) handleShareUnlock(w http.ResponseWriter, r *http.Request) {
	_, sh, ok := a.findShare(w, r)
	if !ok {
		return
	}
	if sh.PasswordHash != "" {
		key := a.clientKey(r) + " " + sh.ID
		if !a.shareLimit.allow(key) {
			w.Header().Set("Retry-After", "300")
			a.render(w, http.StatusTooManyRequests, "password.html", sharePage{ID: sh.ID, Error: "Zu viele Versuche. Bitte in 5 Minuten noch einmal probieren."})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		password := r.PostFormValue("password")
		valid := false
		if password != "" && len(password) <= maxSharePassword {
			var err error
			if valid, err = verifyPassword(r.Context(), sh.PasswordHash, password); err != nil {
				if errors.Is(err, errBusy) {
					w.Header().Set("Retry-After", "5")
					a.render(w, http.StatusServiceUnavailable, "password.html", sharePage{ID: sh.ID, Error: "Der Server ist gerade ausgelastet. Bitte gleich noch einmal probieren."})
					return
				}
				log.Printf("Passwortprüfung: %v", err)
			}
		}
		if !valid {
			a.render(w, http.StatusUnauthorized, "password.html", sharePage{ID: sh.ID, Error: "Das Passwort stimmt nicht."})
			return
		}
		a.shareLimit.clear(key)
		token := a.unlockToken(sh, time.Now().Add(unlockLifetime).Unix())
		a.setCookie(w, r, "eagleshare_unlock", token, "/s/"+sh.ID, http.SameSiteLaxMode, unlockLifetime)
	}
	http.Redirect(w, r, "/s/"+sh.ID, http.StatusSeeOther)
}

// openShare is findShare for downloads: a locked share leads to its page.
func (a *app) openShare(w http.ResponseWriter, r *http.Request) (*state, share, bool) {
	s, sh, ok := a.findShare(w, r)
	if ok && !a.unlocked(r, sh) {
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
	a.renderUnavailable(w)
}

// serveFile sends a file as a download. It reports false, with nothing sent
// yet, if the file is gone from the disk.
func (a *app) serveFile(w http.ResponseWriter, r *http.Request, f file) bool {
	h, info, err := a.openFile(f)
	if err != nil {
		log.Printf("Datei %q: %v", f.DiskName, err)
		return false
	}
	defer h.Close()
	attachment(w, f.Name, "application/octet-stream")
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
	attachment(w, cleanName(name+".zip"), "application/zip")
	if r.Method == http.MethodHead {
		return
	}
	a.countDownload(sh.ID)
	z := zip.NewWriter(newIdleWriter(w))
	used := map[string]bool{}
	for _, id := range sh.FileIDs {
		f, ok := s.file(id)
		if !ok {
			continue
		}
		if err := a.addToZip(z, f, used); err != nil {
			log.Printf("ZIP mit %q abgebrochen: %v", f.DiskName, err)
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
		log.Printf("Datei %q fehlt im ZIP: %v", f.DiskName, err)
		return nil // the page already shows it as unavailable
	}
	defer h.Close()
	name := f.Name
	for n := 2; used[strings.ToLower(name)]; n++ {
		name = numbered(f.Name, n)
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
		log.Printf("Downloads nicht gezählt: %v", err)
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

func formatSize(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1000 && i < len(units)-1 {
		v /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d\u00a0B", n)
	}
	return strings.Replace(fmt.Sprintf("%.1f\u00a0%s", v, units[i]), ".", ",", 1)
}

func formatDate(t time.Time) string { return t.Local().Format("02.01.2006, 15:04 Uhr") }
