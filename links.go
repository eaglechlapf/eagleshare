package main

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// What download links and upload links have in common.

const (
	maxTitle        = 120
	maxLinkPassword = 256
)

type linkOptions struct {
	Title     string     `json:"title"`
	Password  string     `json:"password"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

// linkChanges are the options for a link that exists. An empty password keeps
// the current one.
type linkChanges struct {
	linkOptions
	RemovePassword bool `json:"removePassword"`
}

// newHash returns the hash to store: that of the new password if there is one.
func (c linkChanges) newHash(entered, current string) string {
	if entered != "" {
		return entered
	}
	if c.RemovePassword {
		return ""
	}
	return current
}

// prepare checks the options and returns the hash of the password, which is
// empty without one. It reports false after it has answered with an error.
// An expired link may keep its expiry date, which is current then.
func (o *linkOptions) prepare(w http.ResponseWriter, r *http.Request, current *time.Time) (hash string, ok bool) {
	unchanged := o.ExpiresAt != nil && current != nil && o.ExpiresAt.Equal(*current)
	o.Title = strings.TrimSpace(o.Title)
	switch {
	case utf8.RuneCountInString(o.Title) > maxTitle:
		writeError(w, http.StatusBadRequest, "The title is too long.")
		return "", false
	case len(o.Password) > maxLinkPassword:
		writeError(w, http.StatusBadRequest, "The password is too long.")
		return "", false
	case o.ExpiresAt != nil && !unchanged && !o.ExpiresAt.After(time.Now()):
		writeError(w, http.StatusBadRequest, "The expiry date must be in the future.")
		return "", false
	case o.Password == "":
		return "", true
	}
	hash, err := hashPassword(r.Context(), o.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "The password could not be saved.")
		return "", false
	}
	return hash, true
}

// gate is the password check in front of a link.
type gate struct {
	ID     string
	Hash   string // empty: no password
	Path   string // address of the page behind it
	Upload bool
	Title  string // shown before the password, so only set if that is wanted
}

type gatePage struct {
	Path   string
	Upload bool
	Title  string
	Error  string
}

func (a *app) renderGate(w http.ResponseWriter, r *http.Request, status int, g gate, message string) {
	a.render(w, r, status, "password.html", gatePage{Path: g.Path, Upload: g.Upload, Title: g.Title, Error: message})
}

// unlock handles the password form and leads back to the page.
func (a *app) unlock(w http.ResponseWriter, r *http.Request, g gate) {
	if g.Hash != "" {
		key := a.clientKey(r) + " " + g.ID
		if !a.shareLimit.allow(key) {
			w.Header().Set("Retry-After", "300")
			a.renderGate(w, r, http.StatusTooManyRequests, g, "Too many attempts. Please try again in 5 minutes.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		password := r.PostFormValue("password")
		valid := false
		if password != "" && len(password) <= maxLinkPassword {
			var err error
			if valid, err = verifyPassword(r.Context(), g.Hash, password); err != nil {
				if errors.Is(err, errBusy) {
					w.Header().Set("Retry-After", "5")
					a.renderGate(w, r, http.StatusServiceUnavailable, g, "The server is busy right now. Please try again in a moment.")
					return
				}
				log.Printf("Password check: %v", err)
			}
		}
		if !valid {
			a.renderGate(w, r, http.StatusUnauthorized, g, "Wrong password.")
			return
		}
		a.shareLimit.clear(key)
		token := a.unlockToken(g, time.Now().Add(unlockLifetime).Unix())
		a.setCookie(w, r, "eagleshare_unlock", token, g.Path, http.SameSiteLaxMode, unlockLifetime)
	}
	http.Redirect(w, r, g.Path, http.StatusSeeOther)
}

func answerLinkUpdate(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "This link no longer exists.")
	case err != nil:
		writeDiskError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
