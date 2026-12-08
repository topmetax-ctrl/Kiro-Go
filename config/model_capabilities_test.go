package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// resetModelCapabilities puts the embedded catalogs back after a test that
// installed an overlay, so later tests see the shipped data.
func resetModelCapabilities(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := LoadModelCapabilities(""); err != nil {
			t.Fatalf("reset capabilities: %v", err)
		}
	})
}

func TestEmbeddedModelCapabilitiesParse(t *testing.T) {
	cats, err := parseCapabilityCatalogs(embeddedModelCapabilities)
	if err != nil {
		t.Fatalf("embedded model_capabilities.json does not parse: %v", err)
	}
	anth, ok := cats["anthropic"]
	if !ok || len(anth.Models) == 0 {
		t.Fatalf("embedded data has no anthropic models: %+v", cats)
	}
	if len(anth.ServerToolTypePrefixes) == 0 {
		t.Fatal("anthropic catalog lists no server tool type prefixes")
	}
	// A typo in a thinking type would make the entry silently match nothing.
	known := map[string]bool{"adaptive": true, "enabled": true, "between_tools": true, "disabled": true}
	for id, caps := range anth.Models {
		for _, tt := range caps.RejectedThinkingTypes {
			if !known[tt] {
				t.Errorf("model %s: unknown thinking type %q", id, tt)
			}
		}
	}
}

// The two capabilities are independent, so each row is checked on both axes
// against the documentation it was transcribed from.
func TestEmbeddedModelCapabilitiesMatchDocs(t *testing.T) {
	cases := []struct {
		model           string
		rejectsForced   bool
		rejectsDisabled bool
		rejectsEnabled  bool
		rejectsAdaptive bool
		rejectsBetween  bool
	}{
		{"claude-opus-5-5", true, true, true, false, true},
		{"claude-sonnet-5-5", true, true, true, false, false},
		{"claude-fable-5-1", true, true, true, false, true},
		{"claude-mythos-5-1", true, true, true, false, true},
		{"claude-fable-5", false, true, true, false, true},
		{"claude-haiku-5-5", false, false, true, false, true},
		{"claude-opus-5", false, false, true, false, true},
		{"claude-opus-4-5", false, false, false, true, true},
	}
	for _, c := range cases {
		got, ok := LookupModelCapabilities("anthropic", c.model)
		if !ok {
			t.Fatalf("%s missing from the anthropic catalog", c.model)
		}
		m := got.Model
		if m.RejectsForcedToolChoice() != c.rejectsForced ||
			m.RejectsThinkingType("disabled") != c.rejectsDisabled ||
			m.RejectsThinkingType("enabled") != c.rejectsEnabled ||
			m.RejectsThinkingType("adaptive") != c.rejectsAdaptive ||
			m.RejectsThinkingType("between_tools") != c.rejectsBetween {
			t.Errorf("%s: got %+v", c.model, m)
		}
	}
}

func TestLookupModelCapabilitiesIsExact(t *testing.T) {
	if _, ok := LookupModelCapabilities("anthropic", "  CLAUDE-OPUS-5-5 "); !ok {
		t.Error("lookup must ignore case and surrounding space")
	}
	// Provider aliases are not the documented model: no guessing.
	for _, alias := range []string{
		"claude-opus-5.5", "claude-opus-5.5[1m]", "claude-opus-5-5-thinking",
		"claude-fable-5-thinking-max", "claude-fable-5-dd-raw.cursor-grok-4.6-xhigh-fast",
		"anthropic.claude-opus-5-5", "gpt-5.6-sol",
	} {
		if _, ok := LookupModelCapabilities("anthropic", alias); ok {
			t.Errorf("%q must not match any catalog entry", alias)
		}
	}
	if _, ok := LookupModelCapabilities("no-such-catalog", "claude-opus-5-5"); ok {
		t.Error("an unknown catalog must match nothing")
	}
}

func TestModelCapabilitiesOverlay(t *testing.T) {
	resetModelCapabilities(t)
	path := filepath.Join(t.TempDir(), "model_capabilities.json")
	overlay := `{"catalogs":{"anthropic":{
		"serverToolTypePrefixes":["web_search_"],
		"models":{
			"claude-opus-6":{"forcedToolChoice":false,"rejectedThinkingTypes":["disabled"]},
			"claude-opus-5-5":{}
		}}}}`
	if err := os.WriteFile(path, []byte(overlay), 0600); err != nil {
		t.Fatal(err)
	}
	used, err := LoadModelCapabilities(path)
	if err != nil || !used {
		t.Fatalf("overlay not applied: used=%v err=%v", used, err)
	}
	added, ok := LookupModelCapabilities("anthropic", "claude-opus-6")
	if !ok || !added.Model.RejectsForcedToolChoice() || !added.Model.RejectsThinkingType("disabled") {
		t.Errorf("overlay model not added: %+v ok=%v", added, ok)
	}
	if len(added.ServerToolTypePrefixes) != 1 || added.ServerToolTypePrefixes[0] != "web_search_" {
		t.Errorf("overlay prefixes not applied: %v", added.ServerToolTypePrefixes)
	}
	cleared, ok := LookupModelCapabilities("anthropic", "claude-opus-5-5")
	if !ok || cleared.Model.RejectsForcedToolChoice() || cleared.Model.RejectsThinkingType("disabled") {
		t.Errorf("an empty overlay entry must clear the restrictions: %+v", cleared)
	}
	if _, ok := LookupModelCapabilities("anthropic", "claude-sonnet-5-5"); !ok {
		t.Error("entries the overlay does not mention must survive")
	}
}

func TestModelCapabilitiesOverlayFailuresKeepEmbedded(t *testing.T) {
	resetModelCapabilities(t)
	dir := t.TempDir()

	used, err := LoadModelCapabilities(filepath.Join(dir, "absent.json"))
	if used || err != nil {
		t.Fatalf("a missing overlay is normal: used=%v err=%v", used, err)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"catalogs":`), 0600); err != nil {
		t.Fatal(err)
	}
	used, err = LoadModelCapabilities(bad)
	if used || err == nil || !strings.Contains(err.Error(), "ignored") {
		t.Fatalf("an invalid overlay must be reported and ignored: used=%v err=%v", used, err)
	}
	if got, ok := LookupModelCapabilities("anthropic", "claude-opus-5-5"); !ok || !got.Model.RejectsForcedToolChoice() {
		t.Errorf("embedded data must stay in effect after a bad overlay: %+v ok=%v", got, ok)
	}
}

func TestProviderCapabilityCatalog(t *testing.T) {
	cases := []struct {
		raw       string
		resolved  string
		validates bool
	}{
		{"", "", true},
		{"anthropic", "anthropic", true},
		{" Anthropic ", "anthropic", true},
		{"openai", "", false},
	}
	for _, c := range cases {
		p := UpstreamProvider{Name: "p", CapabilityCatalog: c.raw}
		if got := p.CapabilityCatalogResolved(); got != c.resolved {
			t.Errorf("%q resolved to %q, want %q", c.raw, got, c.resolved)
		}
		if err := p.ValidateCapabilityCatalog(); (err == nil) != c.validates {
			t.Errorf("%q validate err=%v, want ok=%v", c.raw, err, c.validates)
		}
	}
}
