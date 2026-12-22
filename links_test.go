package main

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func (c *client) unlockStatus(page, password string) int {
	c.t.Helper()
	status, _, _ := c.do("POST", page, strings.NewReader(url.Values{"password": {password}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	return status
}

func TestChangeShare(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("a.txt", "hello")
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "Old", "password": "adler", "fileIds": []string{f.ID}}, &sh)
	page, api := "/s/"+sh.ID, "/api/shares/"+sh.ID
	v := newClient(t, c.base)
	open := func() bool {
		_, body, _ := v.do("GET", page+"/file/"+f.ID, nil) // leads to the password page if locked
		return string(body) == "hello"
	}
	v.unlockStatus(page, "adler")
	if !open() {
		t.Fatal("cannot open the share")
	}

	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	c.api(204, "PUT", api, map[string]any{"title": "New", "expiresAt": expires}, nil)
	got, _ := a.store.snapshot().share(sh.ID)
	if got.Title != "New" || !got.ExpiresAt.Equal(expires) || len(got.FileIDs) != 1 || !open() {
		t.Errorf("after changing title and date: %+v", got)
	}
	c.api(204, "PUT", api, map[string]any{"password": "falke"}, nil)
	if open() {
		t.Error("the old password still opens the share")
	}
	if v.unlockStatus(page, "adler") != 401 || v.unlockStatus(page, "falke") != 200 || !open() {
		t.Error("the new password does not work")
	}
	c.api(204, "PUT", api, map[string]any{"removePassword": true}, nil)
	v = newClient(t, c.base)
	if !open() {
		t.Error("the password is still there")
	}

	past := time.Now().Add(-time.Hour).UTC()
	c.api(400, "PUT", api, map[string]any{"expiresAt": past}, nil)
	c.api(400, "PUT", api, map[string]any{"title": strings.Repeat("x", 121)}, nil)
	a.store.update(func(s *state) error { s.Shares[0].ExpiresAt = &past; return nil })
	c.api(204, "PUT", api, map[string]any{"title": "Still expired", "expiresAt": past}, nil)
	if open() {
		t.Error("an expired share is open")
	}
	c.api(204, "PUT", api, map[string]any{}, nil)
	if !open() {
		t.Error("a share without expiry date is still expired")
	}
	c.api(404, "PUT", "/api/shares/nope", map[string]any{}, nil)
}

func TestChangeUploadLink(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	link := c.uploadLink(map[string]any{"title": "Old", "maxFiles": 1, "maxFileSize": 5})
	api := strings.Replace(link, "/u/", "/api/upload-links/", 1)
	v := newClient(t, c.base)
	v.send(link, "a", "a")
	v.startSending(403, link, "b", 1)
	c.api(204, "PUT", api, map[string]any{"title": "New", "maxFiles": 2, "maxFileSize": 8}, nil)
	s := c.state()
	if l := s.UploadLinks[0]; l.Received != 1 || l.Title != "New" || s.Files[0].LinkTitle != "New" {
		t.Errorf("after the change: %+v %+v", l, s.Files[0])
	}
	v.startSending(413, link, "b", 9)
	path := v.startSending(201, link, "b", 8)
	// Fewer files than have arrived: the link is full.
	c.api(204, "PUT", api, map[string]any{"maxFiles": 1}, nil)
	v.api(200, "PUT", path+"?offset=0", "12345678", nil)
	v.api(403, "POST", path+"/complete", nil, nil)
	c.api(204, "PUT", api, map[string]any{"password": "adler"}, nil)
	v.startSending(401, link, "c", 1)
	if v.unlockStatus(link, "adler") != 200 {
		t.Error("the password does not work")
	}
	v.startSending(201, link, "c", 1)
	c.api(204, "PUT", api, map[string]any{"title": "kept"}, nil)
	if l, _ := a.store.snapshot().uploadLink(s.UploadLinks[0].ID); l.PasswordHash == "" {
		t.Error("the password is gone")
	}
	c.api(400, "PUT", api, map[string]any{"maxFiles": 1001}, nil)
	c.api(404, "PUT", "/api/upload-links/nope", map[string]any{}, nil)
}
