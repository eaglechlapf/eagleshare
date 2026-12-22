package main

import (
	"archive/zip"
	"bytes"
	"net/http"
	"strings"
	"testing"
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
	if got := strings.Join(names, ", "); got != "A.txt, a (2).txt, visitor.lnk" {
		t.Errorf("the ZIP has %s", got)
	}

	// Knowing the addresses is not enough.
	stranger := newClient(t, c.base)
	for _, path := range []string{"/api/files/" + ids[0] + "/download", "/api/zips/" + order.ID} {
		if status, body, _ := stranger.do("GET", path, nil); status != http.StatusUnauthorized || strings.Contains(string(body), "two") {
			t.Errorf("%s without a session: %d", path, status)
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
