package proxy

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// useBrandDir points the brand routes at a fresh directory holding files, and
// returns the directory's parent so a test can place files just outside it.
func useBrandDir(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "brand")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prev := brandDir
	brandDir = dir
	t.Cleanup(func() { brandDir = prev })
	return root
}

func brandCall(h *Handler, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", nil)
	// Set the decoded path directly, as the server does after unescaping, so
	// a test can send what an escaped URL turns into.
	req.URL.Path = path
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBrandAssetsServeKnownFiles(t *testing.T) {
	useBrandDir(t, map[string]string{
		"vibecc-logo.svg":      "<svg/>",
		"icon-192.png":         "png-bytes",
		"favicon.ico":          "ico-bytes",
		"apple-touch-icon.png": "apple-bytes",
		"site.webmanifest":     `{"name":"VibeCC"}`,
	})
	h := &Handler{}
	cases := []struct {
		path, body, contentType string
	}{
		{"/brand/vibecc-logo.svg", "<svg/>", "image/svg+xml"},
		{"/brand/icon-192.png", "png-bytes", "image/png"},
		{"/brand/favicon.ico", "ico-bytes", "image/x-icon"},
		{"/brand/site.webmanifest", `{"name":"VibeCC"}`, "application/manifest+json"},
		{"/favicon.ico", "ico-bytes", "image/x-icon"},
		{"/apple-touch-icon.png", "apple-bytes", "image/png"},
	}
	for _, c := range cases {
		rec := brandCall(h, http.MethodGet, c.path)
		if rec.Code != http.StatusOK || rec.Body.String() != c.body {
			t.Fatalf("%s: status=%d body=%q", c.path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != c.contentType {
			t.Fatalf("%s: content type %q, want %q", c.path, got, c.contentType)
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=86400" {
			t.Fatalf("%s: cache control %q", c.path, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s: nosniff %q", c.path, got)
		}
		// Only an SVG is a document that could run script when opened.
		csp := rec.Header().Get("Content-Security-Policy")
		if wantCSP := c.contentType == "image/svg+xml"; wantCSP != (csp == "default-src 'none'; style-src 'unsafe-inline'; sandbox") {
			t.Fatalf("%s: content security policy %q", c.path, csp)
		}
	}
	rec := brandCall(h, http.MethodHead, "/favicon.ico")
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "image/x-icon" {
		t.Fatalf("HEAD: status=%d len=%d headers=%v", rec.Code, rec.Body.Len(), rec.Header())
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := brandCall(h, method, "/brand/vibecc-logo.svg")
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: status=%d allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
}

// Only a plain file name of an allowed type inside the brand directory is
// reachable; everything else is 404 without touching other files.
func TestBrandAssetsRefuseEverythingElse(t *testing.T) {
	root := useBrandDir(t, map[string]string{
		"logo.svg":    "<svg/>",
		"app.js":      "alert(1)",
		"index.html":  "<html>",
		".hidden.svg": "<svg/>",
	})
	if err := os.WriteFile(filepath.Join(root, "secret.svg"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(brandDir, "folder.svg"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink in the brand directory cannot reach a file outside it, by a
	// relative or an absolute target.
	if err := os.Symlink("../secret.svg", filepath.Join(brandDir, "leak.svg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "secret.svg"), filepath.Join(brandDir, "leak-abs.svg")); err != nil {
		t.Fatal(err)
	}
	h := &Handler{}
	for _, p := range []string{
		"/brand/../secret.svg",
		"/brand/..%2fsecret.svg",
		"/brand/./logo.svg",
		"/brand/sub/logo.svg",
		"/brand//logo.svg",
		"/brand/",
		"/brand/app.js",
		"/brand/index.html",
		"/brand/logo.svgz",
		"/brand/logo.svg.map",
		"/brand/Logo.SVG",
		"/brand/.hidden.svg",
		"/brand/missing.svg",
		"/brand/leak.svg",
		"/brand/leak-abs.svg",
		"/brand/folder.svg",
		"/brand/logo.svg/",
		"/brand/logo.svg\x00.png",
	} {
		rec := brandCall(h, http.MethodGet, p)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%q: status=%d body=%q", p, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "" {
			t.Fatalf("%q: a 404 must not be cached as an asset", p)
		}
	}

	// The root aliases are 404 while their files do not exist yet.
	useBrandDir(t, nil)
	for _, p := range []string{"/favicon.ico", "/apple-touch-icon.png"} {
		if rec := brandCall(h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Fatalf("%s without its file: status=%d", p, rec.Code)
		}
	}
}
