package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"botIAask/config"
)

func TestStaticAssetsRevalidateWithETag(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/static/app.js", nil)
	rec := httptest.NewRecorder()
	s.handleStatic(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() < 1000 {
		t.Fatalf("first load: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("missing validators: etag=%q cc=%q", etag, rec.Header().Get("Cache-Control"))
	}

	req = httptest.NewRequest(http.MethodGet, "/static/app.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	s.handleStatic(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("revalidation: %d with %d body bytes", rec.Code, rec.Body.Len())
	}

	rec = httptest.NewRecorder()
	s.handleStatic(rec, httptest.NewRequest(http.MethodGet, "/static/secret.txt", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown asset: %d", rec.Code)
	}
}

func TestStaticAssetsGzip(t *testing.T) {
	s := &Server{}
	get := func(encoding, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", encoding)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		s.handleDashboard(rec, req)
		return rec
	}
	plain, zipped := get("", ""), get("gzip, br", "")
	if plain.Header().Get("Content-Encoding") != "" || zipped.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("encodings: %q, %q", plain.Header().Get("Content-Encoding"), zipped.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(zipped.Body)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(zr); err != nil || !bytes.Equal(body, plain.Body.Bytes()) {
		t.Fatalf("unzipped page differs from the plain one (err %v)", err)
	}
	// Each encoding has its own validator, and a proxy may have weakened it.
	tag := zipped.Header().Get("ETag")
	if tag == plain.Header().Get("ETag") || get("gzip", "W/"+tag).Code != http.StatusNotModified || get("", tag).Code != http.StatusOK {
		t.Fatalf("validators mixed up: %q %q", tag, plain.Header().Get("ETag"))
	}
}

// The dashboard page is served as is, so a template action in it would reach the browser raw.
func TestDashboardPageHasNoTemplateActions(t *testing.T) {
	if bytes.Contains(staticAssets()["/static/index.html"].body, []byte("{{")) {
		t.Fatal("index.html is not executed as a template (handleDashboard)")
	}
}

// A busy port is reported and does not leave the server marked as running.
func TestStartReportsBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Web.Host, cfg.Web.Port = "127.0.0.1", ln.Addr().(*net.TCPAddr).Port
	s := &Server{cfg: cfg}
	if err := s.Start(); err == nil {
		t.Fatal("Start on a busy port returned nil")
	}
	ln.Close()
	if err := s.Start(); err != nil {
		t.Fatalf("Start once the port is free: %v", err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}
