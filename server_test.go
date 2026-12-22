package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testPassword = "correct horse battery"

type client struct {
	t *testing.T
	*http.Client
	base string
}

func newTestApp(t *testing.T) (*app, *client) {
	t.Helper()
	cfg := config{UploadDir: t.TempDir(), ConfigDir: t.TempDir(), AdminPassword: testPassword}
	st, err := openStore(filepath.Join(cfg.ConfigDir, "eagleshare.json"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := newApp(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	return a, newClient(t, srv.URL)
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t, &http.Client{Jar: jar}, base}
}

func (c *client) do(method, path string, body io.Reader, header ...string) (int, []byte, http.Header) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, body)
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header
}

func (c *client) api(want int, method, path string, in, out any) {
	c.t.Helper()
	var body io.Reader
	if s, ok := in.(string); ok {
		body = strings.NewReader(s)
	} else if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	status, b, _ := c.do(method, path, body, "X-EagleShare", "1")
	if status != want {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, status, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatal(err)
		}
	}
}

func (c *client) login() {
	c.t.Helper()
	c.api(204, "POST", "/api/login", map[string]string{"password": testPassword}, nil)
}

func (c *client) upload(name, content string) fileView {
	c.t.Helper()
	var up struct{ ID string }
	c.api(201, "POST", "/api/uploads", map[string]any{"name": name, "size": len(content)}, &up)
	half := len(content) / 2
	if half > 0 {
		c.api(200, "PUT", "/api/uploads/"+up.ID+"?offset=0", content[:half], nil)
	}
	if len(content) > 0 {
		c.api(200, "PUT", "/api/uploads/"+up.ID+"?offset="+strconv.Itoa(half), content[half:], nil)
	}
	var f fileView
	c.api(201, "POST", "/api/uploads/"+up.ID+"/complete", nil, &f)
	return f
}

func TestAdminNeedsLoginAndHeader(t *testing.T) {
	_, c := newTestApp(t)
	for _, req := range [][2]string{
		{"GET", "/api/state"}, {"GET", "/api/changes"}, {"GET", "/api/files/x/download"}, {"POST", "/api/zips"}, {"GET", "/api/zips/x"}, {"POST", "/api/uploads"}, {"PUT", "/api/uploads/x"}, {"GET", "/api/uploads/x"}, {"DELETE", "/api/uploads/x"},
		{"POST", "/api/uploads/x/complete"}, {"POST", "/api/files/move"}, {"POST", "/api/folders"}, {"PUT", "/api/folders/x"}, {"DELETE", "/api/folders/x"}, {"PUT", "/api/files/x"}, {"POST", "/api/files/delete"}, {"POST", "/api/shares"}, {"DELETE", "/api/shares/x"}, {"POST", "/api/upload-links"}, {"DELETE", "/api/upload-links/x"}, {"PUT", "/api/shares/x"}, {"PUT", "/api/upload-links/x"}, {"POST", "/api/logout"},
	} {
		c.api(401, req[0], req[1], nil, nil)
	}
	c.api(401, "POST", "/api/login", map[string]string{"password": "wrong"}, nil)
	c.login()
	c.api(200, "GET", "/api/state", nil, nil)
	if status, _, _ := c.do("GET", "/api/state", nil); status != 403 {
		t.Errorf("without the header: %d, want 403", status)
	}
	u, _ := url.Parse(c.base)
	cookies := c.Jar.Cookies(u)
	c.api(204, "POST", "/api/logout", nil, nil)
	c.Jar.SetCookies(u, cookies)
	c.api(401, "GET", "/api/state", nil, nil) // the old cookie is dead
}

func TestLoginIsRateLimited(t *testing.T) {
	_, c := newTestApp(t)
	for range 10 {
		c.api(401, "POST", "/api/login", map[string]string{"password": "wrong"}, nil)
	}
	c.api(429, "POST", "/api/login", map[string]string{"password": testPassword}, nil)
}

func TestKnownBrowserIsNotLockedOut(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	stranger := newClient(t, c.base)
	for range 11 {
		stranger.do("POST", "/api/login", strings.NewReader(`{"password":"wrong"}`), "X-EagleShare", "1")
	}
	stranger.api(429, "POST", "/api/login", map[string]string{"password": testPassword}, nil)
	c.login()
	// A made-up device cookie does not get its own attempts.
	stranger.api(429, "POST", "/api/login", map[string]string{"password": testPassword}, nil)
	status, _, _ := stranger.do("POST", "/api/login", strings.NewReader("{}"), "X-EagleShare", "1", "Cookie", deviceCookie+"=abc.def")
	if status != 429 {
		t.Errorf("forged device cookie: %d", status)
	}
	for range 10 {
		c.api(401, "POST", "/api/login", map[string]string{"password": "wrong"}, nil)
	}
	c.api(429, "POST", "/api/login", map[string]string{"password": testPassword}, nil)
}

func TestGuessingFromManyAddressesIsLimited(t *testing.T) {
	a, _ := newTestApp(t)
	a.cfg.TrustProxy = true
	allowed := 0
	for i := range 1000 {
		r := httptest.NewRequest("POST", "/api/login", nil)
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.%d.%d", i/250, i%250))
		if _, ok := a.allowLogin(r); ok {
			allowed++
		}
	}
	if allowed != 200 {
		t.Errorf("%d attempts allowed, want 200", allowed)
	}
}

func TestConnectionLimits(t *testing.T) {
	for remote, want := range map[string]string{
		"172.18.0.1:5": "", "127.0.0.1:5": "", "[fe80::1%eth0]:5": "", "[::ffff:10.0.0.1]:5": "",
		"198.51.100.7:5": "198.51.100.7", "[2001:db8:1:2::9]:5": "2001:db8:1:2::/64",
	} {
		if got := connectionKey(remote); got != want {
			t.Errorf("%s: %q, want %q", remote, got, want)
		}
	}
	l := limitListener(nil, 10, 2)
	for range 2 {
		l.slots <- struct{}{}
		if !l.enter("a") {
			t.Fatal("refused too early")
		}
	}
	if l.enter("a") || !l.enter("b") || !l.enter("") {
		t.Error("the limit must apply to one client only")
	}
	l.leave("a")
	if !l.enter("a") {
		t.Error("a closed connection still counts")
	}
}

func TestFilesAreOnlyReadThroughSlots(t *testing.T) {
	if _, ok := any(&slowFile{}).(io.WriterTo); ok {
		t.Error("io.Copy would bypass diskSlots")
	}
}

func TestFullLimiterStillAdmitsNewCallers(t *testing.T) {
	l := newLimiter(2, time.Hour)
	for range 3 {
		l.allow("blocked")
	}
	for i := range maxLimiterKeys + 5 {
		if !l.allow(strconv.Itoa(i)) {
			t.Fatalf("caller %d refused", i)
		}
	}
	if l.allow("blocked") {
		t.Error("filling the table lifted a block")
	}
	if len(l.m) > maxLimiterKeys {
		t.Errorf("%d keys", len(l.m))
	}
}

func TestPublicFiles(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	public, private := c.upload("offen.txt", "open"), c.upload("intern.txt", "private")
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{private.ID}}, nil)
	guest := newClient(t, c.base)
	if _, b, _ := guest.do("GET", "/", nil); strings.Contains(string(b), "offen.txt") {
		t.Error("a new file is public by default")
	}
	c.api(204, "PUT", "/api/files/"+public.ID, map[string]bool{"public": true}, nil)
	_, b, _ := guest.do("GET", "/", nil)
	if s := string(b); !strings.Contains(s, "offen.txt") || strings.Contains(s, "intern.txt") {
		t.Errorf("start page: %s", s)
	}
	if status, b, _ := guest.do("GET", "/public/"+public.ID, nil); status != 200 || string(b) != "open" {
		t.Errorf("public download: %d %q", status, b)
	}
	if status, _, _ := guest.do("GET", "/public/"+private.ID, nil); status != 404 {
		t.Errorf("private file through /public: %d", status)
	}
	c.api(204, "PUT", "/api/files/"+public.ID, map[string]bool{"public": false}, nil)
	if status, _, _ := guest.do("GET", "/public/"+public.ID, nil); status != 404 {
		t.Errorf("hidden again: %d", status)
	}
}

func TestFoldersAndSearch(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	flyer, secret, loose := c.upload("Flyer Übersicht.pdf", "f"), c.upload("Flyer geheim.pdf", "s"), c.upload("lose.txt", "l")
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{secret.ID}}, nil)
	guest := newClient(t, c.base)
	get := func(path string) (int, string) {
		status, b, _ := guest.do("GET", path, nil)
		return status, string(b)
	}
	var moved, hidden struct{ FolderID, ID string }
	c.api(200, "POST", "/api/files/move", map[string]any{"fileIds": []string{flyer.ID, secret.ID}, "newFolder": " Sommerfest "}, &moved)
	c.api(201, "POST", "/api/folders", map[string]string{"name": "Interna"}, &hidden)

	// Moving alone publishes nothing, and neither the folder nor its name shows.
	if _, page := get("/"); strings.Contains(page, "Sommerfest") || strings.Contains(page, "Flyer") {
		t.Errorf("moving published something: %s", page)
	}
	if status, page := get("/folder/" + moved.FolderID); status != 404 || strings.Contains(page, "Sommerfest") {
		t.Errorf("folder without public files: %d", status)
	}

	c.api(200, "POST", "/api/files/move", map[string]any{"fileIds": []string{flyer.ID, loose.ID}, "folderId": moved.FolderID, "publish": true}, nil)
	c.api(200, "POST", "/api/files/move", map[string]any{"fileIds": []string{loose.ID}, "folderId": ""}, nil)
	_, page := get("/")
	for text, want := range map[string]bool{"Sommerfest": true, "1 file<": true, "lose.txt": true, "Übersicht": false, "geheim": false, "Interna": false} {
		if strings.Contains(page, text) != want {
			t.Errorf("start page, %q: want %v", text, want)
		}
	}
	if status, page := get("/folder/" + moved.FolderID); status != 200 || !strings.Contains(page, "Übersicht") || strings.Contains(page, "geheim") || strings.Contains(page, "lose") {
		t.Errorf("folder page %d: %s", status, page)
	}

	for query, want := range map[string]string{"flyer": "Übersicht", "UBERSICHT pdf": "Übersicht", "u\u0308bers": "Übersicht", "sommerfest": "Übersicht", "lose": "lose.txt"} {
		if _, page := get("/?q=" + url.QueryEscape(query)); !strings.Contains(page, want) || strings.Contains(page, secret.ID) {
			t.Errorf("search %q: %s", query, page)
		}
	}
	for _, query := range []string{"geheim", "interna", "flyer lose"} {
		if _, page := get("/?q=" + url.QueryEscape(query)); !strings.Contains(page, "No file found") || strings.Contains(page, "/public/") {
			t.Errorf("search %q found something: %s", query, page)
		}
	}
	if _, page := get("/?q=" + url.QueryEscape(`"><script>alert(1)</script>`)); strings.Contains(page, "<script>alert") {
		t.Error("the query is not escaped")
	}

	c.api(409, "POST", "/api/folders", map[string]string{"name": "sommerfest"}, nil)
	c.api(400, "POST", "/api/folders", map[string]string{"name": " \u202e "}, nil)
	c.api(404, "POST", "/api/files/move", map[string]any{"fileIds": []string{flyer.ID}, "folderId": "weg"}, nil)
	c.api(204, "PUT", "/api/folders/"+moved.FolderID, map[string]string{"name": "SOMMERFEST"}, nil)
	c.api(204, "DELETE", "/api/folders/"+moved.FolderID, nil, nil)
	if _, page := get("/"); !strings.Contains(page, "Übersicht") || strings.Contains(page, "SOMMERFEST") || strings.Contains(page, "geheim") {
		t.Errorf("after deleting the folder: %s", page)
	}
	if n := len(a.store.snapshot().Files); n != 3 {
		t.Errorf("%d files left, want 3", n)
	}
}

func TestStuckRequestsAreClosed(t *testing.T) {
	a, _ := newTestApp(t)
	srv := httptest.NewUnstartedServer(a.handler())
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()
	for _, request := range []string{"POST /api/login", "POST /s/x", "POST /", "GET /healthz"} {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, request+" HTTP/1.1\r\nHost: x\r\nX-EagleShare: 1\r\nContent-Length: 100\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadAll(conn); err != nil {
			t.Errorf("%s: still open: %v", request, err)
		}
		conn.Close()
	}
}

func TestHeaderLinesAreLimited(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ConnState: expectNextRequest, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, n)
	})}
	go srv.Serve(limitListener(inner, 10, 10))
	defer srv.Close()
	send := func(requests ...string) (answers int) {
		t.Helper()
		conn, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		answer := bufio.NewReader(conn)
		for _, request := range requests {
			io.WriteString(conn, request)
			res, err := http.ReadResponse(answer, nil)
			if err != nil || res.StatusCode != 200 {
				return answers
			}
			io.Copy(io.Discard, res.Body)
			answers++
		}
		return answers
	}
	lines := func(n int) string { return strings.Repeat("a:\r\n", n) }
	body := strings.Repeat("\n", 5000)
	post := "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 5000\r\n"
	normal := post + lines(90) + "\r\n" + body
	if n := send(normal, normal, "\r\n"+normal); n != 3 {
		t.Errorf("%d of 3 normal requests answered", n)
	}
	for _, bad := range []string{post + lines(100) + "\r\n" + body, "\r\n" + post + lines(100) + "\r\n" + body, "\n\n" + post + lines(100) + "\r\n" + body} {
		if n := send(normal, bad); n != 1 {
			t.Errorf("%d answers, want only the first", n)
		}
	}
	if n := send("GET / HTTP/1.1\n" + strings.Repeat("a:\n", 100)); n != 0 {
		t.Error("too many lines without an end were accepted")
	}
}

func TestUploadShareDownload(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f1 := c.upload("Bericht für Österreich.pdf", "hello world")
	f2 := c.upload("Bericht für Österreich.pdf", "second")
	empty := c.upload("leer.txt", "")
	if f2.DiskName != "Bericht für Österreich (2).pdf" {
		t.Errorf("disk name %q", f2.DiskName)
	}
	if b, _ := os.ReadFile(filepath.Join(a.cfg.UploadDir, f1.DiskName)); string(b) != "hello world" {
		t.Errorf("on disk: %q", b)
	}

	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "<b>Titel</b>", "fileIds": []string{f1.ID, f2.ID, empty.ID}}, &sh)
	guest := newClient(t, c.base)
	status, page, _ := guest.do("GET", "/s/"+sh.ID, nil)
	if status != 200 || !strings.Contains(string(page), "&lt;b&gt;Titel") || strings.Contains(string(page), "<b>Titel") {
		t.Errorf("share page %d: %s", status, page)
	}
	status, body, h := guest.do("GET", "/s/"+sh.ID+"/file/"+f1.ID, nil)
	if status != 200 || string(body) != "hello world" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || h.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("download %d %q %v", status, body, h)
	}
	if status, body, _ = guest.do("GET", "/s/"+sh.ID+"/file/"+f1.ID, nil, "Range", "bytes=6-"); status != 206 || string(body) != "world" {
		t.Errorf("range %d %q", status, body)
	}
	_, body, _ = guest.do("GET", "/s/"+sh.ID+"/zip", nil)
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(z.File) != 3 || z.File[0].Name != f1.Name || z.File[1].Name != "Bericht für Österreich (2).pdf" {
		t.Errorf("zip entries: %v, %v", z.File[0].Name, z.File[1].Name)
	}
	a.flushDownloads()
	if got, _ := a.store.snapshot().share(sh.ID); got.Downloads != 2 {
		t.Errorf("downloads %d, want 2", got.Downloads)
	}

	c.api(204, "POST", "/api/files/delete", map[string]any{"fileIds": []string{f1.ID}}, nil)
	a.emptyTrash()
	if status, _, _ := guest.do("GET", "/s/"+sh.ID+"/file/"+f1.ID, nil); status != 404 {
		t.Errorf("deleted file: %d", status)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.UploadDir, f1.DiskName)); !os.IsNotExist(err) {
		t.Error("deleted file is still on disk")
	}
	c.api(204, "DELETE", "/api/shares/"+sh.ID, nil, nil)
	if status, _, _ := guest.do("GET", "/s/"+sh.ID, nil); status != 404 {
		t.Errorf("deleted share: %d", status)
	}

	// Everything must survive a restart.
	again, err := openStore(a.store.path)
	if err != nil || len(again.snapshot().Files) != 2 {
		t.Errorf("after restart: %v %v", again, err)
	}
}

func TestShareOnlyGivesItsOwnFiles(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	shared, private := c.upload("a.txt", "a"), c.upload("b.txt", "b")
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{shared.ID}}, &sh)
	if status, _, _ := newClient(t, c.base).do("GET", "/s/"+sh.ID+"/file/"+private.ID, nil); status != 404 {
		t.Errorf("file outside the share: %d", status)
	}
}

func TestSharePassword(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	f := c.upload("geheim.txt", "secret")
	var sh, other shareView
	c.api(201, "POST", "/api/shares", map[string]any{"title": "Projekt X", "fileIds": []string{f.ID}, "password": "pässwort"}, &sh)
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{f.ID}, "password": "anderes"}, &other)
	guest := newClient(t, c.base)
	unlock := func(id, pw string) (int, string) {
		status, b, _ := guest.do("POST", "/s/"+id, strings.NewReader(url.Values{"password": {pw}}.Encode()), "Content-Type", "application/x-www-form-urlencoded")
		return status, string(b)
	}
	for _, path := range []string{"", "/zip", "/file/" + f.ID} {
		_, b, h := guest.do("GET", "/s/"+sh.ID+path, nil)
		if s := string(b); strings.Contains(s, "secret") || strings.Contains(s, "geheim.txt") || strings.Contains(s, "Projekt X") || h.Get("Content-Disposition") != "" {
			t.Errorf("%q leaks without password: %s", path, s)
		}
	}
	if status, _ := unlock(sh.ID, "falsch"); status != 401 {
		t.Errorf("wrong password: %d", status)
	}
	if status, page := unlock(sh.ID, "pässwort"); status != 200 || !strings.Contains(page, "Projekt X") {
		t.Errorf("right password: %d %s", status, page)
	}
	if _, b, _ := guest.do("GET", "/s/"+sh.ID+"/file/"+f.ID, nil); string(b) != "secret" {
		t.Errorf("download after unlock: %q", b)
	}
	if _, b, _ := guest.do("GET", "/s/"+other.ID+"/file/"+f.ID, nil); string(b) == "secret" {
		t.Error("the unlock also opened another share")
	}
	for range 10 {
		unlock(other.ID, "falsch")
	}
	if status, _ := unlock(other.ID, "anderes"); status != 429 {
		t.Errorf("after 10 wrong passwords: %d, want 429", status)
	}
}

func TestShareExpires(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("a.txt", "a")
	c.api(400, "POST", "/api/shares", map[string]any{"fileIds": []string{f.ID}, "expiresAt": time.Now().Add(-time.Minute)}, nil)
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{f.ID}, "expiresAt": time.Now().Add(time.Hour)}, &sh)
	if status, _, _ := c.do("GET", "/s/"+sh.ID, nil); status != 200 {
		t.Errorf("before expiry: %d", status)
	}
	past := time.Now().Add(-time.Second)
	a.store.update(func(s *state) error { s.Shares[0].ExpiresAt = &past; return nil })
	for _, path := range []string{"", "/zip", "/file/" + f.ID} {
		if status, _, _ := c.do("GET", "/s/"+sh.ID+path, nil); status != 404 {
			t.Errorf("%q after expiry: %d", path, status)
		}
	}
}

func TestUploadChecks(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	var up struct{ ID string }
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "a", "size": 4}, &up)
	path := "/api/uploads/" + up.ID
	c.api(409, "PUT", path+"?offset=2", "ab", nil)
	c.api(200, "PUT", path+"?offset=0", "ab", nil)
	c.api(409, "POST", path+"/complete", nil, nil)
	c.api(413, "PUT", path+"?offset=2", "cdef", nil)
	c.api(204, "DELETE", path, nil, nil)
	c.api(404, "GET", path, nil, nil)
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "b", "size": 4}, nil)
	waitForParts(a)
	a.dropStaleUploads(0)
	if left, _ := os.ReadDir(filepath.Join(a.cfg.UploadDir, partsDir)); len(left) != 0 {
		t.Errorf("leftovers: %v", left)
	}
}

// waitForParts waits until the files of all unfinished uploads are created,
// which happens in the background.
func waitForParts(a *app) {
	a.uploadsMu.Lock()
	uploads := slices.Collect(maps.Values(a.uploads))
	a.uploadsMu.Unlock()
	for _, u := range uploads {
		<-u.created
	}
}

func TestSymlinkIsNotServed(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("a.txt", "a")
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{f.ID}}, &sh)
	path := filepath.Join(a.cfg.UploadDir, f.DiskName)
	os.Remove(path)
	os.Symlink(a.store.path, path)
	if status, _, _ := c.do("GET", "/s/"+sh.ID+"/file/"+f.ID, nil); status != 404 {
		t.Errorf("symlink: %d", status)
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"foto.jpg": "foto.jpg", "../../etc/passwd": "passwd", `C:\Users\x\a.txt`: "a.txt", "..": "file", "": "file", "a/": "file",
		"a:b?.txt": "a_b_.txt", "con.txt": "_con.txt", "NUL": "_NUL", "console.log": "console.log", "ende. . ": "ende", "x\x00\ny": "xy",
		"rechnung\u202Efdp.exe": "rechnungfdp.exe", ".env": ".env", partsDir: "_" + partsDir, "Grüße 🦅.txt": "Grüße 🦅.txt",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
	long := cleanName(strings.Repeat("ü", 300) + ".pdf")
	if len(long) > maxNameBytes || !strings.HasSuffix(long, "ü.pdf") {
		t.Errorf("long name: %q", long)
	}
}

func TestAssetsHaveVersionedAddresses(t *testing.T) {
	a, c := newTestApp(t)
	_, page, _ := c.do("GET", "/admin", nil)
	links := regexp.MustCompile(`(?:src|href)="(/static/[^"]+)"`).FindAllStringSubmatch(string(page), -1)
	if len(links) != 5 {
		t.Fatalf("%d assets on the login page: %s", len(links), page)
	}
	for _, link := range links {
		status, _, h := c.do("GET", link[1], nil)
		if status != 200 || !strings.Contains(link[1], a.assetVersion) || !strings.Contains(h.Get("Cache-Control"), "immutable") {
			t.Errorf("%s: %d %q", link[1], status, h.Get("Cache-Control"))
		}
		if status, _, _ := c.do("GET", strings.Replace(link[1], a.assetVersion, "alt", 1), nil); status != 404 {
			t.Errorf("%s in another version: %d, want 404", link[1], status)
		}
	}
}

func TestMaxFileSize(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, "500MB": 500e6, " 2 gb ": 2e9, "1,5GB": 15e8, "1.5G": 15e8, "2TB": 2e12} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"500", "-1GB", "viel", "2GBB", "1.2.3GB"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) was accepted", in)
		}
	}
	a, c := newTestApp(t)
	c.login()
	a.cfg.MaxFileSize = 5
	c.upload("passt.txt", "12345")
	c.api(413, "POST", "/api/uploads", map[string]any{"name": "a", "size": 6}, nil)
	var up struct{ ID string }
	c.api(201, "POST", "/api/uploads", map[string]any{"name": "gelogen", "size": 1}, &up)
	c.api(413, "PUT", "/api/uploads/"+up.ID+"?offset=0", "123456", nil)
}

func TestLanguage(t *testing.T) {
	for header, want := range map[string]string{
		"": "en", "de": "de", "de-CH,de;q=0.9,en;q=0.8": "de", "en-US,en;q=0.9,de;q=0.8": "en", "fr": "en",
		"fr,de;q=0.7,en;q=0.3": "de", "en;q=0.2, DE;q=0.4": "de", "de;q=0": "en", "de;q=x": "en", "den": "en",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Language", header)
		if got := language(r); got != want {
			t.Errorf("%q: %s, want %s", header, got, want)
		}
	}
	_, c := newTestApp(t)
	c.login()
	f := c.upload("a.txt", strings.Repeat("a", 1500))
	var sh shareView
	c.api(201, "POST", "/api/shares", map[string]any{"fileIds": []string{f.ID}, "password": "x", "expiresAt": time.Now().Add(time.Hour)}, &sh)
	for _, path := range []string{"/", "/admin", "/s/" + sh.ID, "/s/weg", "/?q=nichts"} {
		_, en, _ := c.do("GET", path, nil, "Accept-Language", "en")
		_, de, _ := c.do("GET", path, nil, "Accept-Language", "de")
		if !strings.Contains(string(en), `<html lang="en">`) || !strings.Contains(string(de), `<html lang="de">`) || strings.ContainsAny(string(en), "äöüßÄÖÜ") {
			t.Errorf("%s: wrong language", path)
		}
	}
	form := strings.NewReader("password=x")
	if _, page, _ := c.do("POST", "/s/"+sh.ID, form, "Accept-Language", "de", "Content-Type", "application/x-www-form-urlencoded"); !strings.Contains(string(page), "1,5\u00a0KB") || !strings.Contains(string(page), "verfügbar bis ") {
		t.Errorf("German share page: %s", page)
	}
	if _, page, _ := c.do("GET", "/s/"+sh.ID, nil); !strings.Contains(string(page), "1.5\u00a0KB") || !strings.Contains(string(page), "available until ") {
		t.Errorf("English share page: %s", page)
	}
}

func TestLanguageSwitch(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	f := c.upload("bericht.txt", "x")
	c.api(204, "PUT", "/api/files/"+f.ID, map[string]bool{"public": true}, nil)
	for _, path := range []string{"/", "/admin", "/s/weg", "/?q=bericht"} {
		if _, page, _ := c.do("GET", path, nil); !strings.Contains(string(page), "lang=de\"") {
			t.Errorf("%s has no switch", path)
		}
	}
	_, page, _ := c.do("GET", "/?q=bericht", nil)
	link := html.UnescapeString(regexp.MustCompile(`href="(\?[^"]*lang=de)"`).FindStringSubmatch(string(page))[1])
	_, page, _ = c.do("GET", "/"+link, nil, "Accept-Language", "en")
	if !strings.Contains(string(page), "1 Datei gefunden") {
		t.Errorf("after switching: %s", page)
	}
	// The choice stays, on other pages too, and beats the browser's language.
	if _, page, _ := c.do("GET", "/admin", nil, "Accept-Language", "en"); !strings.Contains(string(page), `<html lang="de">`) {
		t.Error("the choice was forgotten")
	}
	if _, page, _ := c.do("GET", "/admin?lang=xx", nil); !strings.Contains(string(page), `<html lang="de">`) {
		t.Error("an unknown language changed something")
	}
	for _, path := range []string{"//evil.example/", `/\evil.example`, "///evil.example"} {
		r := httptest.NewRequest("GET", "/?lang=de", nil)
		r.URL.Path = path
		w := httptest.NewRecorder()
		a.switchLanguage(w, r)
		if to, err := url.Parse(w.Header().Get("Location")); err != nil || to.Host != "" || strings.HasPrefix(to.Path, "//") || strings.HasPrefix(to.Path, `/\`) {
			t.Errorf("%s leads to %q", path, w.Header().Get("Location"))
		}
	}
}

// Every text in the code needs a translation, with the same placeholders.
func TestTranslationsAreComplete(t *testing.T) {
	const str = `"((?:[^"\\]|\\.)*)"`
	const jsStr = `'((?:[^'\\]|\\.)*)'`
	used := map[string]bool{}
	collect := func(glob string, patterns ...string) {
		paths, _ := filepath.Glob(glob)
		for _, path := range paths {
			b, _ := os.ReadFile(path)
			for _, p := range patterns {
				for _, m := range regexp.MustCompile(p).FindAllStringSubmatch(string(b), -1) {
					for _, text := range m[1:] {
						used[strings.ReplaceAll(text, `\'`, `'`)] = true
					}
				}
			}
		}
	}
	collect("web/templates/*.html", `\bt `+str, `\bcount \S+ `+str+` `+str, `\bcount \([^)]*\) `+str+` `+str)
	collect("web/static/*.js", `\bt\(`+jsStr, `\bcount\([^']*`+jsStr+`, `+jsStr, `body\.error \|\| `+jsStr)
	collect("[a-z]*.go", `writeError\(w, [\w.]+, `+str, `renderGate\(w, r, [\w.]+, g, `+str, `"error": `+str)
	if len(used) < 100 {
		t.Fatalf("only %d texts found, the patterns are out of date", len(used))
	}
	for _, lang := range languages[1:] {
		messages, err := loadMessages(lang)
		if err != nil {
			t.Fatal(err)
		}
		placeholders := func(s string) string {
			found := regexp.MustCompile(`\{\w+\}`).FindAllString(s, -1)
			sort.Strings(found)
			return strings.Join(found, " ")
		}
		for text := range used {
			if messages[text] == "" {
				t.Errorf("%s: no translation for %q", lang, text)
			}
		}
		for text, translated := range messages {
			if !used[text] {
				t.Errorf("%s: %q is not used any more", lang, text)
			}
			if placeholders(text) != placeholders(translated) {
				t.Errorf("%s: placeholders differ in %q", lang, text)
			}
		}
	}
}

func TestFileIcons(t *testing.T) {
	for name, want := range map[string]string{"a.PDF": "pdf", "foto.jpeg": "image", "backup.tar.gz": "archive", "ohne": "", "x.unbekannt": ""} {
		if got := (fileView{Name: name}).Icon(); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestClientKey(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 2001:db8:1:2:3::4")
	if got := (&app{}).clientKey(r); got != "10.0.0.1" {
		t.Errorf("untrusted: %s", got)
	}
	proxied := &app{cfg: config{TrustProxy: true}}
	for header, want := range map[string]string{
		"6.6.6.6, 2001:db8:1:2:3::4": "2001:db8:1:2::/64", "198.51.100.7:4711": "198.51.100.7", "[2001:db8::1]:80": "2001:db8::/64", "unsinn": "10.0.0.1",
	} {
		r.Header.Set("X-Forwarded-For", header)
		if got := proxied.clientKey(r); got != want {
			t.Errorf("trusted %q: %s, want %s", header, got, want)
		}
	}
}

func TestChangesAreReportedAtOnce(t *testing.T) {
	a, c := newTestApp(t)
	c.login()
	link := c.uploadLink(nil)
	type answer struct{ Version int }
	var state, now answer
	c.api(200, "GET", "/api/state", nil, &state)
	c.api(200, "GET", "/api/changes?version=-1", nil, &now) // an old version: no waiting
	if now != state {
		t.Errorf("version %d, the state says %d", now.Version, state.Version)
	}
	wait := func() chan answer {
		got := make(chan answer, 1)
		go func() {
			var next answer
			c.api(200, "GET", fmt.Sprintf("/api/changes?version=%d", state.Version), nil, &next)
			got <- next
		}()
		return got
	}
	got := wait()
	select {
	case <-got:
		t.Fatal("answered without a change")
	case <-time.After(100 * time.Millisecond):
	}
	newClient(t, c.base).send(link, "from a visitor.txt", "x")
	select {
	case next := <-got:
		if next.Version != state.Version+1 {
			t.Errorf("version %d after %d", next.Version, state.Version)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the change was not reported")
	}

	// Waiting pages must not hold up the end of the service.
	c.api(200, "GET", "/api/state", nil, &state)
	stopping := make(chan struct{})
	a.stopping = stopping
	got = wait()
	close(stopping)
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting although the service stops")
	}
}
