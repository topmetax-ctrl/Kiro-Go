package proxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"testing"
)

// Every string the usage portal asks for must exist in every locale. A missing
// key renders as the raw key name (e.g. "portal.sse.session_expired"), so the
// portal names its keys in full and this test reads them straight from the page.
func TestPortalLocaleKeysExist(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	web := filepath.Join(filepath.Dir(file), "..", "web")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(web, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(b)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`'((?:portal|lang)\.[A-Za-z0-9_.]+)'`).FindAllStringSubmatch(read("usage.js"), -1) {
		keys[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`data-i18n(?:-placeholder|-aria-label)?="([^"]+)"`).FindAllStringSubmatch(read("usage.html"), -1) {
		keys[m[1]] = true
	}
	// The only key built from a prefix is the language picker's "lang." + code.
	for k := range keys {
		if k[len(k)-1] == '.' {
			delete(keys, k)
		}
	}
	for _, code := range []string{"en", "vi", "zh"} {
		keys["lang."+code] = true
	}
	if len(keys) < 50 {
		t.Fatalf("found only %d keys; the extraction pattern no longer matches the page", len(keys))
	}
	for _, lang := range []string{"en", "vi", "zh"} {
		var dict map[string]interface{}
		if err := json.Unmarshal([]byte(read(filepath.Join("locales", lang+".json"))), &dict); err != nil {
			t.Fatalf("%s.json: %v", lang, err)
		}
		var missing []string
		for k := range keys {
			if s, ok := dict[k].(string); !ok || s == "" {
				missing = append(missing, k)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("%s.json is missing %d portal strings: %v", lang, len(missing), missing)
		}
	}
}
