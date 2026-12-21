package sessionsync

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// SessionFile reads a website-held file by hash from this host's own route,
// reads one byte past the size asked so an oversize body shows, and reports a
// file the website does not serve.
func TestSessionFile(t *testing.T) {
	sha := strings.Repeat("a", 64)
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		if !strings.HasSuffix(r.URL.Path, "/"+sha) {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL+apiPath, func() (string, error) { return "ApiKey org:hex", nil }, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.SessionFile(t.Context(), "h1", sha, 10)
	if err != nil || string(got) != "0123456789" {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.HasSuffix(path, "/hosts/h1/session-files/"+sha) || auth != "ApiKey org:hex" {
		t.Errorf("path %q auth %q", path, auth)
	}
	if got, _ := c.SessionFile(t.Context(), "h1", sha, 4); len(got) != 5 {
		t.Errorf("read %d bytes of a body past the size asked, want 5", len(got))
	}
	if _, err := c.SessionFile(t.Context(), "h1", strings.Repeat("b", 64), 10); err == nil {
		t.Error("a missing file was read")
	}
}
