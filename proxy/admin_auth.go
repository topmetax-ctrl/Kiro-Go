package proxy

import (
	"crypto/subtle"
	"net/http"
	"net/url"

	"kiro-go/config"
)

// adminCookieName carries the admin password on requests that cannot send the
// X-Admin-Password header: EventSource streams (forward events, console log)
// and plain navigations such as the forward-events CSV export.
const adminCookieName = "admin_password"

// adminAuthorized reports whether r carries the admin password.
//
// The header, when present, is the only credential looked at and is compared
// exactly as sent. Otherwise the cookie is used. The admin UI writes the cookie
// with encodeURIComponent, because a cookie value cannot hold every character a
// password can (';', ',', '"', '\', space, non-ASCII), and net/http hands the
// value over without decoding it. So the cookie is accepted either exactly as
// sent (curl, scripts) or once percent-decoded. Comparing only the raw value
// made every password with a symbol such as '@' fail on every
// cookie-authenticated request while header requests kept working, which left
// the live Activity and Console streams on a silent 401.
//
// With no credential at all the result is unchanged from before: it matches
// only an empty configured password.
func adminAuthorized(r *http.Request) bool {
	want := []byte(config.GetPassword())
	if sent := r.Header.Get("X-Admin-Password"); sent != "" {
		return subtle.ConstantTimeCompare([]byte(sent), want) == 1
	}
	c, err := r.Cookie(adminCookieName)
	if err != nil {
		return subtle.ConstantTimeCompare(nil, want) == 1
	}
	if subtle.ConstantTimeCompare([]byte(c.Value), want) == 1 {
		return true
	}
	// PathUnescape, not QueryUnescape: encodeURIComponent writes '+' as %2B and
	// never means a space by '+', so '+' must stay '+'.
	decoded, err := url.PathUnescape(c.Value)
	return err == nil && subtle.ConstantTimeCompare([]byte(decoded), want) == 1
}
