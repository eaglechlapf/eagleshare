package main

import (
	"io"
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

// changes adds the fields that are always required.
func changes(in map[string]any) map[string]any {
	all := map[string]any{"title": "", "expiresAt": nil, "maxFileSize": 0, "maxFiles": 0}
	for field, value := range in {
		all[field] = value
	}
	return all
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
	c.api(204, "PUT", api, changes(map[string]any{"title": "New", "expiresAt": expires}), nil)
	got, _ := a.store.snapshot().share(sh.ID)
	if got.Title != "New" || !got.ExpiresAt.Equal(expires) || len(got.FileIDs) != 1 || !open() {
		t.Errorf("after changing title and date: %+v", got)
	}
	c.api(204, "PUT", api, changes(map[string]any{"password": "falke"}), nil)
	if open() {
		t.Error("the old password still opens the share")
	}
	if v.unlockStatus(page, "adler") != 401 || v.unlockStatus(page, "falke") != 200 || !open() {
		t.Error("the new password does not work")
	}
	c.api(204, "PUT", api, changes(map[string]any{"removePassword": true}), nil)
	v = newClient(t, c.base)
	if !open() {
		t.Error("the password is still there")
	}

	past := time.Now().Add(-time.Hour).UTC()
	c.api(400, "PUT", api, changes(map[string]any{"expiresAt": past}), nil)
	c.api(400, "PUT", api, changes(map[string]any{"title": strings.Repeat("x", 121)}), nil)
	a.store.update(func(s *state) error { s.Shares[0].ExpiresAt = &past; return nil })
	c.api(204, "PUT", api, changes(map[string]any{"title": "Still expired", "expiresAt": past}), nil)
	if open() {
		t.Error("an expired share is open")
	}
	c.api(204, "PUT", api, changes(map[string]any{}), nil)
	if !open() {
		t.Error("a share without expiry date is still expired")
	}
	c.api(404, "PUT", "/api/shares/nope", changes(map[string]any{}), nil)
}

func TestChangeUploadLink(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	link := c.uploadLink(map[string]any{"title": "Old", "maxFiles": 1, "maxFileSize": 5})
	api := strings.Replace(link, "/u/", "/api/upload-links/", 1)
	v := newClient(t, c.base)
	v.send(link, "a", "a")
	v.startSending(403, link, "b", 1)
	c.api(204, "PUT", api, changes(map[string]any{"title": "New", "maxFiles": 2, "maxFileSize": 8}), nil)
	s := c.state()
	if l := s.UploadLinks[0]; l.Received != 1 || l.Title != "New" || s.Files[0].LinkTitle != "New" {
		t.Errorf("after the change: %+v %+v", l, s.Files[0])
	}
	v.startSending(413, link, "b", 9)
	path := v.startSending(201, link, "b", 8)
	// Fewer files than have arrived: the link is full.
	c.api(204, "PUT", api, changes(map[string]any{"maxFiles": 1}), nil)
	v.api(200, "PUT", path+"?offset=0", "12345678", nil)
	v.api(403, "POST", path+"/complete", nil, nil)
	c.api(204, "PUT", api, changes(map[string]any{"password": "adler"}), nil)
	v.startSending(401, link, "c", 1)
	if v.unlockStatus(link, "adler") != 200 {
		t.Error("the password does not work")
	}
	v.startSending(201, link, "c", 1)
	c.api(204, "PUT", api, changes(map[string]any{"title": "kept"}), nil)
	if l, _ := a.store.snapshot().uploadLink(s.UploadLinks[0].ID); l.PasswordHash == "" {
		t.Error("the password is gone")
	}
	c.api(400, "PUT", api, changes(map[string]any{"maxFiles": 1001}), nil)
	c.api(404, "PUT", "/api/upload-links/nope", changes(map[string]any{}), nil)
}

func TestChangeFilesOfShare(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	one, two, three := c.upload("1.txt", "one"), c.upload("2.txt", "two"), c.upload("3.txt", "three")
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "T", "fileIds": []string{one.ID, two.ID}}, &sh)
	api := "/api/shares/" + sh.ID
	v := newClient(t, c.base)
	status := func(f fileView) int {
		code, _, _ := v.do("GET", "/s/"+sh.ID+"/file/"+f.ID, nil)
		return code
	}
	c.api(204, "PUT", api, changes(map[string]any{"title": "T", "fileIds": []string{two.ID, three.ID, three.ID}}), nil)
	if status(one) != 404 || status(two) != 200 || status(three) != 200 {
		t.Errorf("after the change: %d %d %d", status(one), status(two), status(three))
	}
	if got, _ := a.store.snapshot().share(sh.ID); len(got.FileIDs) != 2 {
		t.Errorf("files: %v", got.FileIDs)
	}
	// Nothing changes, not even the title, if a file is wrong or none is left.
	c.api(409, "PUT", api, changes(map[string]any{"title": "X", "fileIds": []string{one.ID, "nope"}}), nil)
	c.api(400, "PUT", api, changes(map[string]any{"title": "X", "fileIds": []string{}}), nil)
	if got, _ := a.store.snapshot().share(sh.ID); len(got.FileIDs) != 2 || got.Title != "T" {
		t.Errorf("after refused changes: %+v", got)
	}
}

func TestIncompleteChangesAreRefused(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("a.txt", "a")
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "T", "expiresAt": time.Now().Add(time.Hour), "fileIds": []string{f.ID}}, &sh)
	link := strings.Replace(c.uploadLink(map[string]any{"maxFiles": 3, "maxFileSize": 5}), "/u/", "/api/upload-links/", 1)
	before := a.store.snapshot()
	for _, body := range []string{`{}`, `null`, `[]`, `"x"`, `{"title":"x"}`, `{"title":"x","expiresAt":"soon"}`, `{"title":"x","expiresAt":null`} {
		c.api(400, "PUT", "/api/shares/"+sh.ID, body, nil)
		c.api(400, "PUT", link, body, nil)
	}
	c.api(400, "PUT", link, `{"title":"x","expiresAt":null,"maxFiles":1}`, nil)
	if a.store.snapshot() != before {
		t.Error("a refused request changed something")
	}
}

// A reader who takes the ZIP slowly must not get what was taken back meanwhile.
func TestRunningZipFollowsChanges(t *testing.T) {
	for name, change := range map[string]map[string]any{
		"file removed": {"fileIds": nil}, "password changed": {"password": "new"},
	} {
		t.Run(name, func(t *testing.T) {
			_, c := newTestApp(t)
			c.login()
			big, secret := c.upload("big.bin", strings.Repeat("x", 60<<20)), c.upload("secret.txt", "taken back")
			var sh shareView
			c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{big.ID, secret.ID}}, &sh)
			res, err := c.Get(c.base + "/s/" + sh.ID + "/zip")
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if _, ok := change["fileIds"]; ok {
				change["fileIds"] = []string{big.ID}
			}
			c.api(204, "PUT", "/api/shares/"+sh.ID, changes(change), nil)
			body, err := io.ReadAll(res.Body)
			if strings.Contains(string(body), "taken back") {
				t.Error("the ZIP has the file")
			}
			if cut := err != nil; cut != (name == "password changed") {
				t.Errorf("end of the download: %v", err)
			}
		})
	}
}
