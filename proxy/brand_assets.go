package proxy

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// brandDir holds the public brand files (logos, favicons, the web manifest).
// Like every other public page file it is relative to the working directory.
// Tests point it at a temporary directory.
var brandDir = "web/brand"

// brandAssetName is the only shape of file name /brand/ serves: lower-case,
// no path separators, no leading dot, and one of the image or manifest
// extensions. Anything else under web/brand stays unreachable.
var brandAssetName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*\.(svg|png|ico|webmanifest)$`)

// brandContentTypes is set explicitly: Go's MIME table has no entry for
// .ico or .webmanifest on every platform, and a sniffed type would vary.
var brandContentTypes = map[string]string{
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".webmanifest": "application/manifest+json",
}

// brandRootAliases are the two icons browsers and iOS fetch from the site
// root without being told where they are.
var brandRootAliases = map[string]string{
	"/favicon.ico":          "favicon.ico",
	"/apple-touch-icon.png": "apple-touch-icon.png",
}

// handleBrandAsset serves /brand/<name>, /favicon.ico and /apple-touch-icon.png
// without authentication. A name of the wrong shape, a missing file or a
// directory is 404; only GET and HEAD are allowed.
func (h *Handler) handleBrandAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := brandRootAliases[r.URL.Path]
	if !ok {
		name = strings.TrimPrefix(r.URL.Path, "/brand/")
	}
	if !brandAssetName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	// The root confines the open to brandDir: a symlink inside it that points
	// elsewhere fails instead of serving the file it points at.
	root, err := os.OpenRoot(brandDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	f, err := root.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	ext := filepath.Ext(name)
	w.Header().Set("Content-Type", brandContentTypes[ext])
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ext == ".svg" {
		// An SVG opened on its own runs as a same-origin document; this keeps
		// any script or external load in a replaced file from running.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, name, info.ModTime(), f)
}
