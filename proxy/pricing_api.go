package proxy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/config"
	"kiro-go/logger"
)

// pricingVersionsListed is how many saved versions the admin pricing page lists.
const pricingVersionsListed = 50

// maxPricingBody bounds an admin save or preview body. A full book at every
// limit (200 models, 16 aliases each) is well under it.
const maxPricingBody = 1 << 20

// adminPricingResponse is GET /admin/api/pricing.
type adminPricingResponse struct {
	Book        billing.Book           `json:"book"`
	Preview     billing.PublicBook     `json:"preview"`
	Versions    []apikey.PriceBookMeta `json:"versions"`
	RouteModels []string               `json:"routeModels"`
}

// pricingFieldsError is the 400 body for a book that fails validation.
type pricingFieldsError struct {
	Error  string               `json:"error"`
	Fields []billing.FieldError `json:"fields"`
}

func writePricingJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writePricingError answers a failed save or preview: 400 with every field
// problem for an invalid book, 500 otherwise.
func writePricingError(w http.ResponseWriter, err error) {
	var ve *billing.ValidationError
	if errors.As(err, &ve) {
		fields := ve.Fields
		if fields == nil {
			fields = []billing.FieldError{}
		}
		writePricingJSON(w, http.StatusBadRequest, pricingFieldsError{Error: "invalid price book", Fields: fields})
		return
	}
	logger.Warnf("[Pricing] %v", err)
	writePricingJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the price book"})
}

// decodePricingBody reads a JSON admin body of at most maxPricingBody bytes.
// A larger body is a 413; a malformed one is a 400 with the parse problem
// reported against the "book" field.
func decodePricingBody(w http.ResponseWriter, r *http.Request, dst interface{}) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxPricingBody)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writePricingJSON(w, http.StatusRequestEntityTooLarge, pricingFieldsError{
				Error:  "request body too large",
				Fields: []billing.FieldError{{Field: "book", Code: billing.CodeTooLong, Args: []interface{}{maxPricingBody}, Message: "the request body is larger than 1 MiB"}},
			})
			return false
		}
		writePricingJSON(w, http.StatusBadRequest, pricingFieldsError{
			Error:  "invalid request body",
			Fields: []billing.FieldError{{Field: "book", Code: billing.CodeInvalidJSON, Message: err.Error()}},
		})
		return false
	}
	return true
}

// writeBookRequired answers a save or preview body that has no book.
func writeBookRequired(w http.ResponseWriter) {
	writePricingJSON(w, http.StatusBadRequest, pricingFieldsError{
		Error:  "invalid price book",
		Fields: []billing.FieldError{{Field: "book", Code: billing.CodeRequired, Message: "book is required"}},
	})
}

// pricingAuthor names who saved a version: the admin and the client address
// the admin allowlist checks. A forwarded header can carry anything, so only
// a parsed address is kept, and without its IPv6 zone, which is free text
// after "%". The author is then at most 47 bytes; the store caps it too.
func pricingAuthor(r *http.Request) string {
	if ip, err := netip.ParseAddr(clientIP(r)); err == nil {
		return "admin (" + ip.WithZone("").String() + ")"
	}
	return "admin"
}

// apiGetPricing GET /admin/api/pricing: the active book, its full preview (all
// rows, hidden ones included), the saved versions and the advertised route
// models the editor can offer.
func (h *Handler) apiGetPricing(w http.ResponseWriter, r *http.Request) {
	book := h.priceBook()
	if book == nil {
		writePricingJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "pricing unavailable"})
		return
	}
	versions := []apikey.PriceBookMeta{}
	if h.keys != nil {
		list, err := h.keys.PriceBookVersions(pricingVersionsListed)
		if err != nil {
			logger.Warnf("[Pricing] list versions: %v", err)
		} else {
			versions = list
		}
	}
	routeModels := config.AdvertisedRouteModels()
	if routeModels == nil {
		routeModels = []string{}
	}
	writePricingJSON(w, http.StatusOK, adminPricingResponse{
		Book:        book.Clone(),
		Preview:     book.Public(true),
		Versions:    versions,
		RouteModels: routeModels,
	})
}

// apiPutPricing PUT /admin/api/pricing {book, note}: saves the book as a new
// version and makes it the active one. The request path picks it up at once.
func (h *Handler) apiPutPricing(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil || h.pricing == nil {
		writePricingJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "pricing unavailable"})
		return
	}
	var req struct {
		Book *billing.Book `json:"book"`
		Note string        `json:"note"`
	}
	if !decodePricingBody(w, r, &req) {
		return
	}
	if req.Book == nil {
		writeBookRequired(w)
		return
	}
	saved, err := h.keys.SavePriceBook(*req.Book, pricingAuthor(r), req.Note)
	if err != nil {
		writePricingError(w, err)
		return
	}
	if !h.pricing.Set(saved) {
		// A concurrent save stored a newer version and is already active.
		logger.Infof("[Pricing] saved price book version %d; a newer version is already active", saved.Version)
	} else {
		logger.Infof("[Pricing] saved price book version %d (published=%v, %d models)", saved.Version, saved.Published, len(saved.Models))
	}
	writePricingJSON(w, http.StatusOK, map[string]interface{}{
		"book":    saved,
		"preview": saved.Public(true),
	})
}

// apiPreviewPricing POST /admin/api/pricing/preview {book}: the read model an
// unsaved draft would publish (all rows), so the editor never computes prices.
func (h *Handler) apiPreviewPricing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Book *billing.Book `json:"book"`
	}
	if !decodePricingBody(w, r, &req) {
		return
	}
	if req.Book == nil {
		writeBookRequired(w)
		return
	}
	draft := req.Book.Clone()
	draft.Prepare()
	if err := draft.Validate(); err != nil {
		writePricingError(w, err)
		return
	}
	writePricingJSON(w, http.StatusOK, draft.Public(true))
}

// apiGetPricingVersion GET /admin/api/pricing/versions/{v}: one saved version.
func (h *Handler) apiGetPricingVersion(w http.ResponseWriter, r *http.Request, raw string) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 || h.keys == nil {
		writePricingJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	book, err := h.keys.PriceBookVersion(v)
	if errors.Is(err, apikey.ErrNotFound) {
		writePricingJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if err != nil {
		logger.Warnf("[Pricing] load version %d: %v", v, err)
		writePricingJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load the price book"})
		return
	}
	writePricingJSON(w, http.StatusOK, map[string]interface{}{"book": book})
}

// pricingChangesResponse is GET /admin/api/pricing/versions/{v}/changes.
// Base is null for the first version, which has nothing to compare.
type pricingChangesResponse struct {
	Version  apikey.PriceBookMeta  `json:"version"`
	Base     *apikey.PriceBookMeta `json:"base"`
	Changes  []billing.Change      `json:"changes"`
	TurnCost []billing.TurnCost    `json:"turnCost"`
}

// writePricingVersionError answers a change request whose version is bad.
func writePricingVersionError(w http.ResponseWriter, status int, code, msg string) {
	writePricingJSON(w, status, map[string]string{"error": msg, "code": code})
}

// parsePricingVersion reads a version number from a path or query value.
func parsePricingVersion(raw string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	return v, err == nil && v > 0
}

// apiGetPricingChanges GET /admin/api/pricing/versions/{v}/changes[?against={u}]:
// what changed from version u (default: the newest version below v) to v,
// and what that does to the typical request's price on every model.
func (h *Handler) apiGetPricingChanges(w http.ResponseWriter, r *http.Request, raw string) {
	v, ok := parsePricingVersion(raw)
	if !ok {
		writePricingVersionError(w, http.StatusBadRequest, "invalid_version", "the version must be a positive whole number")
		return
	}
	var against int64
	explicit := r.URL.Query().Has("against")
	if explicit {
		if against, ok = parsePricingVersion(r.URL.Query().Get("against")); !ok {
			writePricingVersionError(w, http.StatusBadRequest, "invalid_version", "against must be a positive whole number")
			return
		}
	}
	if h.keys == nil {
		writePricingJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "pricing unavailable"})
		return
	}
	load := func(version int64) (billing.Book, apikey.PriceBookMeta, bool) {
		book, meta, err := h.keys.PriceBookWithMeta(version)
		if errors.Is(err, apikey.ErrNotFound) {
			writePricingVersionError(w, http.StatusNotFound, "version_not_found", "price book version "+strconv.FormatInt(version, 10)+" not found")
			return book, meta, false
		}
		if err != nil {
			logger.Warnf("[Pricing] load version %d: %v", version, err)
			writePricingJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load the price book"})
			return book, meta, false
		}
		return book, meta, true
	}
	next, nextMeta, ok := load(v)
	if !ok {
		return
	}
	if !explicit {
		prev, found, err := h.keys.PriceBookVersionBefore(v)
		if err != nil {
			logger.Warnf("[Pricing] find the version before %d: %v", v, err)
			writePricingJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load the price book"})
			return
		}
		if !found {
			writePricingJSON(w, http.StatusOK, pricingChangesResponse{
				Version:  nextMeta,
				Changes:  billing.Diff(nil, &next),
				TurnCost: billing.TurnCosts(nil, &next),
			})
			return
		}
		against = prev
	}
	base, baseMeta, ok := load(against)
	if !ok {
		return
	}
	writePricingJSON(w, http.StatusOK, pricingChangesResponse{
		Version:  nextMeta,
		Base:     &baseMeta,
		Changes:  billing.Diff(&base, &next),
		TurnCost: billing.TurnCosts(&base, &next),
	})
}

// handlePublicPricing GET /api/pricing: the published book's buyer view
// (visible rows only). Unpublished answers 404 pricing_not_published. The
// response is cacheable for a minute and revalidates by version.
func (h *Handler) handlePublicPricing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	book := h.priceBook()
	if book == nil || !book.Published {
		w.Header().Set("Cache-Control", "no-store")
		writePricingJSON(w, http.StatusNotFound, map[string]string{"error": "pricing_not_published"})
		return
	}
	etag := `"pricing-v` + strconv.FormatInt(book.Version, 10) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=60")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writePricingJSON(w, http.StatusOK, book.Public(false))
}

// etagMatches implements If-None-Match's weak comparison against one strong tag.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		tag := strings.TrimSpace(part)
		if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

// pricingPageFiles are the only files the public pricing page serves besides
// its HTML: exact names, so no other file under web/ is reachable this way.
var pricingPageFiles = map[string]bool{
	"pricing.js":  true,
	"pricing.css": true,
}

// handlePricingPage serves the public pricing page. The page renders the
// unpublished state itself, so it is always served.
func (h *Handler) handlePricingPage(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/pricing" || path == "/pricing/" {
		http.ServeFile(w, r, "web/pricing.html")
		return
	}
	name := strings.TrimPrefix(path, "/pricing/")
	if !pricingPageFiles[name] {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, "web/"+name)
}
