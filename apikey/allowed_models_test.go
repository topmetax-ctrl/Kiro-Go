package apikey

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestModelAllowed(t *testing.T) {
	if !ModelAllowed(nil, "anything") {
		t.Fatal("empty list must allow every model")
	}
	list := []string{"claude-opus-5", "gpt-6.1-sol"}
	if !ModelAllowed(list, " claude-opus-5 ") {
		t.Fatal("listed model (padded) must be allowed")
	}
	for _, m := range []string{"claude-opus-5-thinking", "CLAUDE-OPUS-5", "claude-opus", ""} {
		if ModelAllowed(list, m) {
			t.Fatalf("%q must be denied: matching is exact, like route matching", m)
		}
	}
}

func TestNormalizeAllowedModels(t *testing.T) {
	got, err := NormalizeAllowedModels([]string{" b ", "a", "", "b", "  "})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "a,b" {
		t.Fatalf("got %q", got)
	}
	if got, _ := NormalizeAllowedModels([]string{" ", ""}); got != nil {
		t.Fatalf("blank-only list must normalize to nil, got %q", got)
	}
	if _, err := NormalizeAllowedModels([]string{strings.Repeat("x", maxAllowedModelBytes+1)}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("over-long name: err=%v", err)
	}
	many := make([]string, maxAllowedModels+1)
	for i := range many {
		many[i] = fmt.Sprintf("m%d", i)
	}
	if _, err := NormalizeAllowedModels(many); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("too many names: err=%v", err)
	}
}

func TestAllowedModelsCreateUpdateRoundTrip(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "scoped", Enabled: true, AllowedModels: []string{"m2", "m1", "m1"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rec.Key.AllowedModels, ",") != "m1,m2" {
		t.Fatalf("create: %q", rec.Key.AllowedModels)
	}
	got, err := s.Lookup(secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Key.AllowedModels, ",") != "m1,m2" {
		t.Fatalf("lookup: %q", got.Key.AllowedModels)
	}

	// A patch that does not mention the list leaves it alone.
	name := "renamed"
	if rec, err = s.Update(rec.Key.ID, UpdateInput{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(rec.Key.AllowedModels, ",") != "m1,m2" {
		t.Fatalf("unrelated update changed list: %q", rec.Key.AllowedModels)
	}

	only := []string{"m3"}
	if rec, err = s.Update(rec.Key.ID, UpdateInput{AllowedModels: &only}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(rec.Key.AllowedModels, ",") != "m3" {
		t.Fatalf("replace: %q", rec.Key.AllowedModels)
	}

	none := []string{}
	if rec, err = s.Update(rec.Key.ID, UpdateInput{AllowedModels: &none}); err != nil {
		t.Fatal(err)
	}
	if rec.Key.AllowedModels != nil {
		t.Fatalf("clear: %q", rec.Key.AllowedModels)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT metadata FROM api_keys WHERE id=?`, rec.Key.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "{}" {
		t.Fatalf("cleared metadata = %q, want {}", raw)
	}
}

func TestAllowedModelsBatchCreate(t *testing.T) {
	s := testService(t)
	issued, err := s.CreateBatch(2, CreateInput{Name: "team", Enabled: true, AllowedModels: []string{"m1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range issued {
		if strings.Join(it.Record.Key.AllowedModels, ",") != "m1" {
			t.Fatalf("%s: %q", it.Record.Key.Name, it.Record.Key.AllowedModels)
		}
	}
}

func TestAllowedModelsKeepsOtherMetadata(t *testing.T) {
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "meta", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata='{"note":"keep"}' WHERE id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	list := []string{"m1"}
	if _, err := s.Update(rec.Key.ID, UpdateInput{AllowedModels: &list}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT metadata FROM api_keys WHERE id=?`, rec.Key.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"note":"keep"`) || !strings.Contains(raw, `"allowedModels":["m1"]`) {
		t.Fatalf("metadata = %s", raw)
	}
}

// A list that cannot be read must not silently become "every model".
func TestAllowedModelsCorruptMetadataFailsClosed(t *testing.T) {
	s := testService(t)
	rec, secret, err := s.Create(CreateInput{Name: "bad", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata='{"allowedModels":"m1"}' WHERE id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(secret, false); err == nil {
		t.Fatal("authenticate must fail when the model list is unreadable")
	}
}

func TestModelNotAllowedMessageClassifies(t *testing.T) {
	for _, model := range []string{"claude-opus-5", "disabled-expired-model"} {
		msg := ModelNotAllowedMessage(model)
		if got := ClassifyPublicError(403, "permission_error", msg); got != ErrorModelNotAllowed {
			t.Fatalf("%q classified as %s", msg, got)
		}
		if !strings.Contains(msg, "administrator") || !strings.Contains(msg, model) {
			t.Fatalf("message must name the model and the fix: %q", msg)
		}
	}
	if !KnownErrorCode(ErrorModelNotAllowed) {
		t.Fatal("model_not_allowed must be a known public error code")
	}
	// A provider's own 403 must not be mistaken for a key restriction.
	if got := ClassifyPublicError(403, "permission_error", "Your account lacks access"); got == ErrorModelNotAllowed {
		t.Fatal("provider 403 misclassified")
	}
}
