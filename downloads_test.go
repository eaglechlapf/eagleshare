package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdminDownloads(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	c.send(c.uploadLink(nil), "visitor.lnk", "from a visitor")
	c.upload("a.txt", "one")
	c.upload("A.txt", "two")
	var ids []string
	for _, f := range c.state().Files {
		ids = append(ids, f.ID)
		status, body, header := c.do("GET", "/api/files/"+f.ID+"/download", nil)
		if status != 200 || len(body) != int(f.Size) || !strings.HasPrefix(header.Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %d %q %v", f.Name, status, body, header)
		}
	}

	var order struct{ ID string }
	c.api(201, "POST", "/api/zips", map[string]any{"fileIds": append(ids, ids[0])}, &order)
	_, body, _ := c.do("GET", "/api/zips/"+order.ID, nil)
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, ", "); got != "A.txt, a (2).txt, visitor.lnk.blocked" {
		t.Errorf("the ZIP has %s", got)
	}

	// Knowing the addresses is not enough.
	stranger := newClient(t, c.base)
	for _, path := range []string{"/api/files/" + ids[0] + "/download", "/api/zips/" + order.ID} {
		if status, body, _ := stranger.do("GET", path, nil); status != http.StatusUnauthorized || strings.Contains(string(body), "two") {
			t.Errorf("%s without a session: %d", path, status)
		}
	}
	for from, want := range map[string]int{"same-origin": 200, "none": 200, "same-site": 403, "cross-site": 403} {
		for _, path := range []string{"/api/files/" + ids[0] + "/download", "/api/zips/" + order.ID} {
			if status, _, _ := c.do("GET", path, nil, "Sec-Fetch-Site", from); status != want {
				t.Errorf("%s from %s: %d", path, from, status)
			}
		}
	}
	c.api(400, "POST", "/api/zips", map[string]any{"fileIds": []string{}}, nil)
	c.api(409, "POST", "/api/zips", map[string]any{"fileIds": []string{"nope"}}, nil)
	c.api(404, "GET", "/api/files/nope/download", nil, nil)
	for range maxZips {
		c.api(201, "POST", "/api/zips", map[string]any{"fileIds": ids}, nil)
	}
	c.api(404, "GET", "/api/zips/"+order.ID, nil, nil) // only the latest are kept
}

func TestSigningOutEndsWhatIsRunning(t *testing.T) {
	_, c := newTestApp(t)
	c.login()
	big, second := c.upload("big.bin", strings.Repeat("x", 60<<20)), c.upload("second.txt", "after signing out")
	var order struct{ ID string }
	c.api(201, "POST", "/api/zips", map[string]any{"fileIds": []string{big.ID, second.ID}}, &order)
	res, err := c.Get(c.base + "/api/zips/" + order.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var state struct{ Version int }
	c.api(200, "GET", "/api/state", nil, &state)
	req, _ := http.NewRequest("GET", c.base+"/api/changes?version="+strconv.Itoa(state.Version), nil)
	req.Header.Set("X-EagleShare", "1")
	waiting := make(chan int, 1)
	go func() {
		res, err := c.Do(req)
		if err != nil {
			waiting <- 0
			return
		}
		res.Body.Close()
		waiting <- res.StatusCode
	}()
	time.Sleep(100 * time.Millisecond)

	other := newClient(t, c.base)
	other.login()
	c.api(204, "POST", "/api/logout", nil, nil)
	if body, err := io.ReadAll(res.Body); err == nil || strings.Contains(string(body), "after signing out") {
		t.Errorf("the ZIP went on: %v", err)
	}
	other.upload("new.txt", "wakes the waiting request")
	if status := <-waiting; status != http.StatusUnauthorized {
		t.Errorf("the waiting request got %d", status)
	}
}
