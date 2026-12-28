package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func (c *client) uploadLink(options map[string]any) string {
	c.t.Helper()
	var l uploadLinkView
	c.api(201, "POST", "/api/upload-links", options, &l)
	return "/u/" + l.ID
}

func (c *client) startSending(want int, link, name string, size int) string {
	c.t.Helper()
	var up struct{ ID string }
	c.api(want, "POST", link+"/files", map[string]any{"name": name, "size": size}, &up)
	return link + "/files/" + up.ID
}

func (c *client) send(link, name, content string) {
	c.t.Helper()
	path := c.startSending(201, link, name, len(content))
	if content != "" {
		c.api(200, "PUT", path+"?offset=0", content, nil)
	}
	c.api(201, "POST", path+"/complete", nil, nil)
}

func (c *client) state() (s struct {
	Files       []fileView
	UploadLinks []uploadLinkView
}) {
	c.t.Helper()
	c.api(200, "GET", "/api/state", nil, &s)
	return s
}

func TestUploadLink(t *testing.T) {
	a, admin := newTestApp(t)
	admin.login()
	link := admin.uploadLink(map[string]any{"title": "Holiday photos"})
	visitor := newClient(t, admin.base)
	if status, page, _ := visitor.do("GET", link, nil); status != 200 || !strings.Contains(string(page), "Holiday photos") {
		t.Fatalf("page: %d", status)
	}
	path := visitor.startSending(201, link, "secret.txt", 5)
	visitor.api(200, "PUT", path+"?offset=0", "he", nil)
	visitor.api(200, "GET", path, nil, nil)
	visitor.api(200, "PUT", path+"?offset=2", "llo", nil)
	_, body, _ := visitor.do("POST", path+"/complete", nil, "X-EagleShare", "1")
	if got := strings.TrimSpace(string(body)); got != `{"remaining":999}` {
		t.Errorf("the visitor learns %s", got)
	}

	s := admin.state()
	if len(s.Files) != 1 || s.Files[0].Name != "secret.txt" || s.Files[0].Public || s.Files[0].LinkTitle != "Holiday photos" || s.UploadLinks[0].Received != 1 {
		t.Fatalf("state: %+v", s)
	}
	if b, _ := os.ReadFile(filepath.Join(a.cfg.UploadDir, "secret.txt")); string(b) != "hello" {
		t.Errorf("content %q", b)
	}
	for _, page := range []string{link, "/", "/?q=secret"} {
		if _, body, _ := visitor.do("GET", page, nil); strings.Contains(string(body), "secret.txt") {
			t.Errorf("%s shows what arrived", page)
		}
	}
	visitor.api(401, "GET", "/api/state", nil, nil)
	if status, _, _ := visitor.do("POST", link+"/files", strings.NewReader(`{"name":"a","size":1}`)); status != 403 {
		t.Errorf("without the header: %d", status)
	}

	// Without the link the files stay and still say where they came from.
	open := visitor.startSending(201, link, "late.txt", 1)
	admin.api(204, "DELETE", "/api"+strings.Replace(link, "/u/", "/upload-links/", 1), nil, nil)
	visitor.api(404, "PUT", open+"?offset=0", "x", nil)
	visitor.api(404, "POST", link+"/files", map[string]any{"name": "a", "size": 1}, nil)
	if status, _, _ := visitor.do("GET", link, nil); status != 404 {
		t.Errorf("page of a deleted link: %d", status)
	}
	if s := admin.state(); len(s.Files) != 1 || s.Files[0].LinkTitle != "Holiday photos" || len(s.UploadLinks) != 0 {
		t.Errorf("after deleting the link: %+v", s)
	}
	if left, _ := os.ReadDir(filepath.Join(a.cfg.UploadDir, partsDir)); len(left) != 0 {
		t.Errorf("%d unfinished files left", len(left))
	}
}

func TestTitledLinksHaveAFolder(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	folderOf := func(name string) string {
		t.Helper()
		s := a.store.snapshot()
		for _, f := range s.Files {
			if f.Name == name {
				folder, _ := s.folder(f.FolderID)
				return folder.Name
			}
		}
		t.Fatalf("%s has not arrived", name)
		return ""
	}
	expect := func(name, folder string, folders int) {
		t.Helper()
		if got := folderOf(name); got != folder {
			t.Errorf("%s is in %q, want %q", name, got, folder)
		}
		if n := len(a.store.snapshot().Folders); n != folders {
			t.Errorf("%d folders, want %d", n, folders)
		}
	}
	link := c.uploadLink(map[string]any{"title": "Holiday photos"})
	if len(a.store.snapshot().Folders) != 0 {
		t.Error("a folder without files")
	}
	c.send(link, "1.txt", "x")
	c.send(link, "2.txt", "x")
	expect("1.txt", "Holiday photos", 1)
	expect("2.txt", "Holiday photos", 1)
	c.send(c.uploadLink(nil), "3.txt", "x")
	expect("3.txt", "", 1)
	c.send(c.uploadLink(map[string]any{"title": "HOLIDAY photos"}), "4.txt", "x")
	expect("4.txt", "Holiday photos", 1)

	// The files follow a renamed folder, and a deleted one comes back.
	id := a.store.snapshot().Folders[0].ID
	c.api(204, "PUT", "/api/folders/"+id, map[string]any{"name": "Summer"}, nil)
	c.send(link, "5.txt", "x")
	expect("5.txt", "Summer", 1)
	c.api(204, "DELETE", "/api/folders/"+id, nil, nil)
	c.send(link, "6.txt", "x")
	expect("1.txt", "", 1)
	expect("6.txt", "Holiday photos", 1)

	// A new title means a new folder, a removed one none.
	change := func(title string) {
		t.Helper()
		c.api(204, "PUT", "/api"+strings.Replace(link, "/u/", "/upload-links/", 1), map[string]any{"title": title, "expiresAt": nil, "maxFileSize": 0, "maxFiles": 0}, nil)
	}
	long := strings.Repeat("ä", maxFolderName)
	change(long + "bc")
	c.send(link, "7.txt", "x")
	expect("7.txt", long, 2)
	change("")
	c.send(link, "8.txt", "x")
	expect("8.txt", "", 2)
}

func TestUploadLinkLimits(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	for _, bad := range []map[string]any{{"maxFiles": -1}, {"maxFiles": 1001}, {"maxFileSize": -1}, {"title": strings.Repeat("x", 121)}, {"expiresAt": "2020-01-01T00:00:00Z"}} {
		c.api(400, "POST", "/api/upload-links", bad, nil)
	}
	link := c.uploadLink(map[string]any{"maxFiles": 2, "maxFileSize": 10})
	c.startSending(413, link, "big", 11)
	c.startSending(400, link, "negative", -1)
	first := c.startSending(201, link, "a", 1)
	c.startSending(201, link, "b", 1)
	c.startSending(403, link, "c", 1) // unfinished uploads take a place
	c.api(204, "DELETE", first, nil, nil)
	c.send(link, "c", "c")
	c.startSending(403, link, "d", 1)
	// Deleting what arrived does not make room for more.
	c.api(204, "POST", "/api/files/delete", map[string]any{"fileIds": []string{c.state().Files[0].ID}}, nil)
	c.startSending(403, link, "d", 1)

	a.cfg.MaxFileSize = 5 // the server's limit always applies
	c.startSending(413, c.uploadLink(map[string]any{"maxFileSize": 10}), "a", 6)
	c.startSending(413, c.uploadLink(nil), "a", 6)
}

func TestUploadLinkCountHoldsInParallel(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	link := c.uploadLink(map[string]any{"maxFiles": 3})
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			v := newClient(t, c.base)
			_, b, _ := v.do("POST", link+"/files", strings.NewReader(`{"name":"a.txt","size":0}`), "X-EagleShare", "1")
			var up struct{ ID string }
			if json.Unmarshal(b, &up); up.ID != "" {
				v.do("POST", link+"/files/"+up.ID+"/complete", nil, "X-EagleShare", "1")
			}
		})
	}
	wg.Wait()
	if s := c.state(); len(s.Files) != 3 || s.UploadLinks[0].Received != 3 {
		t.Errorf("%d files, %d counted", len(s.Files), s.UploadLinks[0].Received)
	}
}

func TestUploadLinksAreSeparate(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	one, two := c.uploadLink(nil), c.uploadLink(nil)
	id := func(path string) string { return path[strings.LastIndex(path, "/")+1:] }
	visitors := id(c.startSending(201, one, "a", 1))
	var up struct{ ID string }
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "admin", "size": 1}, &up)
	for _, path := range []string{two + "/files/" + visitors, "/api/uploads/" + visitors, one + "/files/" + up.ID} {
		c.api(404, "GET", path, nil, nil)
		c.api(404, "PUT", path+"?offset=0", "x", nil)
		c.api(404, "POST", path+"/complete", nil, nil)
		c.api(404, "DELETE", path, nil, nil)
	}
	c.api(200, "GET", one+"/files/"+visitors, nil, nil)
	c.api(200, "GET", "/api/uploads/"+up.ID, nil, nil)
}

func TestUploadLinkPassword(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	link := c.uploadLink(map[string]any{"title": "Internal", "password": "adler"})
	other := c.uploadLink(map[string]any{"password": "adler"})
	v := newClient(t, c.base)
	if _, page, _ := v.do("GET", link, nil); !strings.Contains(string(page), "<h1>Internal</h1>") || strings.Contains(string(page), `id="drop"`) {
		t.Error("the password page must show the title and nothing else")
	}
	v.startSending(401, link, "a", 1)
	form := func(password string) int {
		status, _, _ := v.do("POST", link, strings.NewReader(url.Values{"password": {password}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
		return status
	}
	if status := form("wrong"); status != 401 {
		t.Errorf("wrong password: %d", status)
	}
	if status := form("adler"); status != 200 {
		t.Errorf("right password: %d", status)
	}
	v.send(link, "a", "a")
	v.startSending(401, other, "a", 1)
	for range 10 {
		form("wrong")
	}
	if status := form("adler"); status != http.StatusTooManyRequests {
		t.Errorf("after 10 wrong passwords: %d", status)
	}
}

func TestUploadLinkExpires(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	link := c.uploadLink(map[string]any{"expiresAt": time.Now().Add(time.Hour)})
	started := c.startSending(201, link, "a", 1)
	a.store.update(func(s *state) error {
		past := time.Now().Add(-time.Second)
		s.UploadLinks[0].ExpiresAt = &past
		return nil
	})
	if status, _, _ := c.do("GET", link, nil); status != 404 {
		t.Errorf("page: %d", status)
	}
	c.startSending(404, link, "b", 1)
	c.api(200, "PUT", started+"?offset=0", "x", nil) // started in time
	c.api(201, "POST", started+"/complete", nil, nil)
}

func TestVisitorsLeaveRoom(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	a.freeSpace = func() (int64, bool) { return minFreeSpace + 100, true }
	link := c.uploadLink(nil)
	c.startSending(507, link, "a", 101)
	c.startSending(201, link, "a", 60)
	c.startSending(507, link, "a", 60) // the first one still needs its 60
	c.startSending(507, link, "a", 1<<63-1)
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "admin", "size": 1000}, nil)

	// Without knowing the free space, only the limits of a link protect the disk.
	a.freeSpace = func() (int64, bool) { return 0, false }
	c.startSending(507, link, "a", 1)
	c.startSending(507, c.uploadLink(map[string]any{"maxFiles": 2}), "a", 1)
	c.startSending(507, c.uploadLink(map[string]any{"maxFileSize": 1000}), "a", 1)
	limited := c.uploadLink(map[string]any{"maxFiles": 2, "maxFileSize": 1000})
	c.api(204, "DELETE", c.startSending(201, limited, "a", 1), nil, nil)

	a.freeSpace = func() (int64, bool) { return 1 << 40, true }
	for range maxUploadsPerLink - 1 {
		c.startSending(201, link, "a", 1)
	}
	c.startSending(429, link, "a", 1)
	for range 2 {
		link = c.uploadLink(nil)
		for range 15 {
			c.startSending(201, link, "a", 1)
		}
	}
	c.startSending(429, link, "a", 1) // 50 for all links together
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "admin", "size": 1}, nil)

	for _, u := range a.uploads {
		u.used = u.used.Add(-visitorIdleTime)
	}
	c.startSending(201, link, "a", 1)
	if n := len(a.uploads); n != 3 {
		t.Errorf("%d unfinished uploads, want the new one and two of the admin", n)
	}
}

func TestActiveWindowsFilesAreDefused(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	link := c.uploadLink(nil)
	for name, onDisk := range map[string]string{
		"Invoice.LNK": "Invoice.LNK.blocked", "Desktop.ini": "Desktop.ini.blocked", "x.library-ms": "x.library-ms.blocked",
		"y.lnk. ": "y.lnk.blocked", "../../z.scf": "z.scf.blocked", "ok.txt": "ok.txt",
	} {
		c.send(link, name, "")
		if f := c.state().Files[0]; f.DiskName != onDisk || f.Name+".blocked" != onDisk && f.Name != onDisk {
			t.Errorf("%q became %q on the disk as %q", name, f.Name, f.DiskName)
		}
	}
	if f := c.upload("mine.lnk", ""); f.DiskName != "mine.lnk" {
		t.Errorf("file of the admin renamed to %q", f.DiskName)
	}
}

// A cancelled upload has to go even while a request is still sending to it.
func TestCancelBusyUpload(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	link := c.uploadLink(nil)
	path := c.startSending(201, link, "a", 5)
	u := a.uploads[path[strings.LastIndex(path, "/")+1:]]
	<-u.created
	u.mu.Lock()
	c.api(204, "DELETE", path, nil, nil)
	a.release(u)
	c.api(404, "GET", path, nil, nil)
	if _, err := os.Stat(u.path); !os.IsNotExist(err) {
		t.Errorf("the partial file is still there: %v", err)
	}
}

func TestStrangersSendOnlySmallRequests(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	link := c.uploadLink(nil)
	v := newClient(t, c.base)
	long := map[string]any{"name": strings.Repeat("x", smallBody), "password": strings.Repeat("x", smallBody)}
	v.api(400, "POST", link+"/files", long, nil)
	v.api(400, "POST", "/api/login", long, nil)
}

func TestAskingForTheStatusDoesNotKeepAnUpload(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	path := c.startSending(201, c.uploadLink(nil), "a", 5)
	u := a.uploads[path[strings.LastIndex(path, "/")+1:]]
	u.used = u.used.Add(time.Minute - visitorIdleTime)
	c.api(200, "GET", path, nil, nil)
	c.api(200, "PUT", path+"?offset=0", "", nil)
	u.used = u.used.Add(-time.Minute)
	// The cleanup skips busy uploads, but the next request ends it as well.
	c.api(404, "PUT", path+"?offset=0", "", nil)
	if len(a.uploads) != 0 {
		t.Error("the upload is still there")
	}
}

func TestLongFileListsFit(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	ids := make([]string, 2000)
	for i := range ids {
		ids[i] = randomID()
	}
	c.api(200, "POST", "/api/files/move", map[string]any{"fileIds": ids}, nil)
	c.api(409, "POST", "/api/shares", map[string]any{"fileIds": ids}, nil)
}
