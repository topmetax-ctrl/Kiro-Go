package proxy

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"kiro-go/config"
)

// The encoded values below are what a browser's encodeURIComponent produces for
// each password, i.e. what the admin UI writes into the admin_password cookie.
// They are literal on purpose: a Go re-implementation of the encoder could share
// a mistake with the code under test.
func TestAdminAuthorizedAcceptsTheCookieTheAdminUIWrites(t *testing.T) {
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		password string
		header   string // X-Admin-Password, "" = not sent
		cookie   string // raw Cookie header value for admin_password, "" = not sent
		want     bool
	}{
		{"header exact", "Adm1n@Kiro!#$&=+", "Adm1n@Kiro!#$&=+", "", true},
		{"header wrong", "Adm1n@Kiro!#$&=+", "nope", "", false},
		{"header is never decoded", "Adm1n@Kiro!#$&=+", "Adm1n%40Kiro!%23%24%26%3D%2B", "", false},
		{"header wins over a valid cookie", "Adm1n@Kiro!#$&=+", "nope", "Adm1n%40Kiro!%23%24%26%3D%2B", false},
		{"cookie as the admin UI encodes it", "Adm1n@Kiro!#$&=+", "", "Adm1n%40Kiro!%23%24%26%3D%2B", true},
		{"cookie raw", "Adm1n@Kiro!#$&=+", "", "Adm1n@Kiro!#$&=+", true},
		{"plus stays plus when decoding", "a+b", "", "a%2Bb", true},
		{"plus is not a space", "a b", "", "a+b", false},
		{"cookie only a cookie can carry encoded", "semi;colon, space \"q\" back\\slash", "", "semi%3Bcolon%2C%20space%20%22q%22%20back%5Cslash", true},
		{"cookie non-ASCII", "mật-khẩu", "", "m%E1%BA%ADt-kh%E1%BA%A9u", true},
		{"literal percent sent raw", "lit%40eral", "", "lit%40eral", true},
		{"literal percent sent encoded", "lit%40eral", "", "lit%2540eral", true},
		{"decoded form of a literal percent is not the password", "lit%40eral", "", "lit@eral", false},
		{"cookie wrong", "Adm1n@Kiro!#$&=+", "", "Adm1n%40Kiro", false},
		{"cookie malformed escape", "Adm1n@Kiro!#$&=+", "", "Adm1n%zzKiro", false},
		{"no credential", "Adm1n@Kiro!#$&=+", "", "", false},
		{"no credential and no password configured", "", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.SetPassword(tc.password)
			r := httptest.NewRequest(http.MethodGet, "/admin/api/version", nil)
			if tc.header != "" {
				r.Header.Set("X-Admin-Password", tc.header)
			}
			if tc.cookie != "" {
				// Set the header directly: http.Request.AddCookie would sanitize
				// the value, which a browser does not.
				r.Header.Set("Cookie", adminCookieName+"="+tc.cookie)
			}
			if got := adminAuthorized(r); got != tc.want {
				t.Fatalf("adminAuthorized = %v, want %v", got, tc.want)
			}
		})
	}
}

// An EventSource can only authenticate with the cookie, so the admin API itself
// must let an encoded cookie through; a 401 here is what stopped the live
// Activity feed.
func TestAdminAPIAcceptsAnEncodedPasswordCookie(t *testing.T) {
	if err := config.Init(filepath.Join(t.TempDir(), "config.json")); err != nil {
		t.Fatal(err)
	}
	config.SetPassword("Adm1n@Kiro!")
	h := &Handler{}
	for cookie, want := range map[string]int{
		"Adm1n%40Kiro!": http.StatusOK,
		"Adm1n%40Kiro":  http.StatusUnauthorized,
	} {
		r := httptest.NewRequest(http.MethodGet, "/admin/api/version", nil)
		r.Header.Set("Cookie", adminCookieName+"="+cookie)
		rec := httptest.NewRecorder()
		h.handleAdminAPI(rec, r)
		if rec.Code != want {
			t.Fatalf("cookie %q: status = %d, want %d; body=%s", cookie, rec.Code, want, rec.Body.String())
		}
	}
}
