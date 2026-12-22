package main

import (
	"net/http"
	"sync"
	"time"
)

// Downloads of the admin. They start like links, which cannot carry our
// header. That is fine: they change nothing, and the browser does not send the
// session cookie along with requests from other sites. ownPage also keeps out
// other subdomains, which count as the same site.

func ownPage(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Browsers leave the header out on plain http.
		if from := r.Header.Get("Sec-Fetch-Site"); from != "" && from != "same-origin" && from != "none" {
			writeError(w, http.StatusForbidden, "Request refused.")
			return
		}
		next(w, r)
	})
}

func (a *app) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	f, ok := a.store.snapshot().file(r.PathValue("id"))
	if !ok || !a.serveFile(w, r, f) {
		writeError(w, http.StatusNotFound, "This file no longer exists.")
	}
}

const (
	maxZips     = 20
	zipLifetime = time.Hour
)

// zips remembers which files the admin wants in a ZIP, because an address has
// no room for a long list.
type zips struct {
	mu sync.Mutex
	m  map[string]zipOrder
}

type zipOrder struct {
	fileIDs []string
	created time.Time
}

func (z *zips) add(ids []string) string {
	z.mu.Lock()
	defer z.mu.Unlock()
	oldest := ""
	for id, order := range z.m {
		if time.Since(order.created) > zipLifetime {
			delete(z.m, id)
		} else if oldest == "" || order.created.Before(z.m[oldest].created) {
			oldest = id
		}
	}
	if len(z.m) >= maxZips {
		delete(z.m, oldest)
	}
	id := randomID()
	z.m[id] = zipOrder{ids, time.Now()}
	return id
}

func (z *zips) get(id string) ([]string, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	order, ok := z.m[id]
	return order.fileIDs, ok
}

func (a *app) handleZipCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FileIDs []string `json:"fileIds"`
	}
	if !readJSON(w, r, listBody, &in) {
		return
	}
	var wanted share // only for its check of the files
	if err := wanted.setFiles(a.store.snapshot(), in.FileIDs); err != nil {
		writeError(w, http.StatusConflict, "One of the files no longer exists.")
		return
	}
	if len(wanted.FileIDs) == 0 {
		writeError(w, http.StatusBadRequest, "Please select at least one file.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": a.zips.add(wanted.FileIDs)})
}

func (a *app) handleZipDownload(w http.ResponseWriter, r *http.Request) {
	ids, ok := a.zips.get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "This download is no longer available.")
		return
	}
	a.serveZip(w, r, "EagleShare", ids, func(id string) (file, bool) {
		if !a.isAdmin(r) { // signed out meanwhile
			panic(http.ErrAbortHandler)
		}
		return a.store.snapshot().file(id)
	})
}
