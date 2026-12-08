package config

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

// Model capability catalogs describe request fields a target model is
// documented to reject. They exist for forward routes that send a request to a
// different model than the one the client named: the client shapes its request
// for the model it believes it is talking to, and the gateway that rewrote the
// model uses the catalog to reconcile the request with the real target.
//
// Every model-specific fact lives in data, never in code:
//
//   - model_capabilities.json, embedded at build time, is transcribed from the
//     provider's own documentation (its "source" and "reviewed" fields say which
//     pages and when).
//   - An optional overlay file of the same shape, next to config.json, lets an
//     operator add a new model or correct an entry without a rebuild. An overlay
//     entry replaces the embedded entry for that model id; an empty entry ({})
//     removes every restriction for it.
//
// Lookups are exact (case-insensitive) on the upstream model id. There is no
// normalization or prefix matching: provider-specific aliases such as
// "claude-fable-5-thinking-max" are not the documented model, and guessing
// would rewrite requests for backends that never rejected them.
//
// A catalog is only consulted for providers that opt in through
// UpstreamProvider.CapabilityCatalog, so a provider that merely reuses an
// Anthropic-looking model name keeps its requests untouched.

//go:embed model_capabilities.json
var embeddedModelCapabilities []byte

// ModelCapabilities is what one model rejects. The zero value rejects nothing.
type ModelCapabilities struct {
	// ForcedToolChoice is false when the model rejects tool_choice "tool" and
	// "any" on every request. Nil means forced tool use is accepted (or unknown),
	// which leaves the request untouched.
	ForcedToolChoice *bool `json:"forcedToolChoice,omitempty"`
	// RejectedThinkingTypes lists the thinking.type values the model answers
	// with a 400 ("adaptive", "enabled", "between_tools", "disabled").
	RejectedThinkingTypes []string `json:"rejectedThinkingTypes,omitempty"`
}

// RejectsForcedToolChoice reports whether forced tool use is documented as
// rejected for this model.
func (c ModelCapabilities) RejectsForcedToolChoice() bool {
	return c.ForcedToolChoice != nil && !*c.ForcedToolChoice
}

// RejectsThinkingType reports whether the model rejects the given thinking.type.
func (c ModelCapabilities) RejectsThinkingType(thinkingType string) bool {
	t := strings.ToLower(strings.TrimSpace(thinkingType))
	if t == "" {
		return false
	}
	for _, r := range c.RejectedThinkingTypes {
		if strings.ToLower(strings.TrimSpace(r)) == t {
			return true
		}
	}
	return false
}

// CapabilityCatalog is one provider family's protocol facts and per-model entries.
type CapabilityCatalog struct {
	// ServerToolTypePrefixes are the tools[].type prefixes of tools the provider
	// itself executes (web search, web fetch). Forcing one of those is a request
	// for the provider to run it, which tool_choice "auto" with that single tool
	// still asks for; forcing a client-executed tool is not, so it is never
	// relaxed.
	ServerToolTypePrefixes []string                     `json:"serverToolTypePrefixes,omitempty"`
	Models                 map[string]ModelCapabilities `json:"models,omitempty"`
}

type capabilityCatalogFile struct {
	Source   []string                     `json:"source,omitempty"`
	Reviewed string                       `json:"reviewed,omitempty"`
	Catalogs map[string]CapabilityCatalog `json:"catalogs"`
}

// TargetCapabilities is the result of a lookup: the model's entry plus the
// protocol facts of the catalog it came from.
type TargetCapabilities struct {
	Model                  ModelCapabilities
	ServerToolTypePrefixes []string
}

// capabilityCatalogs starts as the embedded data, so every caller (including
// tests that never call LoadModelCapabilities) sees the documented catalogs.
var (
	capabilityMu       sync.RWMutex
	capabilityCatalogs = embeddedCapabilityCatalogs()
)

// parseCapabilityCatalogs decodes a catalog file and lowercases its keys so
// lookups can be case-insensitive without normalizing anything else.
func parseCapabilityCatalogs(data []byte) (map[string]CapabilityCatalog, error) {
	var f capabilityCatalogFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	out := make(map[string]CapabilityCatalog, len(f.Catalogs))
	for name, cat := range f.Catalogs {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" {
			return nil, errors.New("catalog with an empty name")
		}
		models := make(map[string]ModelCapabilities, len(cat.Models))
		for id, caps := range cat.Models {
			mid := strings.ToLower(strings.TrimSpace(id))
			if mid == "" {
				return nil, fmt.Errorf("catalog %q: model with an empty id", name)
			}
			models[mid] = caps
		}
		var prefixes []string
		for _, p := range cat.ServerToolTypePrefixes {
			if p = strings.TrimSpace(p); p != "" {
				prefixes = append(prefixes, p)
			}
		}
		if cat.ServerToolTypePrefixes != nil && prefixes == nil {
			prefixes = []string{}
		}
		out[key] = CapabilityCatalog{ServerToolTypePrefixes: prefixes, Models: models}
	}
	return out, nil
}

// mergeCapabilityCatalogs lays overlay over base: an overlay catalog's prefixes
// replace the base list when present, and each overlay model entry replaces the
// base entry with the same id.
func mergeCapabilityCatalogs(base, overlay map[string]CapabilityCatalog) map[string]CapabilityCatalog {
	out := make(map[string]CapabilityCatalog, len(base)+len(overlay))
	for name, cat := range base {
		models := make(map[string]ModelCapabilities, len(cat.Models))
		for id, caps := range cat.Models {
			models[id] = caps
		}
		out[name] = CapabilityCatalog{ServerToolTypePrefixes: cat.ServerToolTypePrefixes, Models: models}
	}
	for name, cat := range overlay {
		merged, ok := out[name]
		if !ok {
			merged = CapabilityCatalog{Models: map[string]ModelCapabilities{}}
		}
		if cat.ServerToolTypePrefixes != nil {
			merged.ServerToolTypePrefixes = cat.ServerToolTypePrefixes
		}
		for id, caps := range cat.Models {
			merged.Models[id] = caps
		}
		out[name] = merged
	}
	return out
}

func embeddedCapabilityCatalogs() map[string]CapabilityCatalog {
	cats, err := parseCapabilityCatalogs(embeddedModelCapabilities)
	if err != nil {
		// The embedded file is covered by tests; reaching this means a broken
		// build. Fail soft: an empty registry relays every request unchanged.
		return map[string]CapabilityCatalog{}
	}
	return cats
}

func currentCapabilityCatalogs() map[string]CapabilityCatalog {
	capabilityMu.RLock()
	defer capabilityMu.RUnlock()
	return capabilityCatalogs
}

// LoadModelCapabilities installs the embedded catalogs plus the optional
// overlay file at overlayPath. A missing overlay is normal. An unreadable or
// invalid overlay is reported and ignored, leaving the embedded catalogs in
// effect, so a typo in a hand-edited file cannot take routing down.
func LoadModelCapabilities(overlayPath string) (overlayUsed bool, err error) {
	cats := embeddedCapabilityCatalogs()
	if p := strings.TrimSpace(overlayPath); p != "" {
		data, readErr := os.ReadFile(p)
		switch {
		case readErr == nil:
			overlay, parseErr := parseCapabilityCatalogs(data)
			if parseErr != nil {
				err = fmt.Errorf("model capability overlay %s ignored: %w", p, parseErr)
			} else {
				cats = mergeCapabilityCatalogs(cats, overlay)
				overlayUsed = true
			}
		case !os.IsNotExist(readErr):
			err = fmt.Errorf("model capability overlay %s ignored: %w", p, readErr)
		}
	}
	capabilityMu.Lock()
	capabilityCatalogs = cats
	capabilityMu.Unlock()
	return overlayUsed, err
}

// KnownCapabilityCatalog reports whether name is a loaded catalog.
func KnownCapabilityCatalog(name string) bool {
	_, ok := currentCapabilityCatalogs()[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// LookupModelCapabilities returns the entry for model in catalog. ok is false
// when the catalog is unknown or does not list the model, in which case the
// caller must relay the request unchanged.
func LookupModelCapabilities(catalog, model string) (TargetCapabilities, bool) {
	cat, ok := currentCapabilityCatalogs()[strings.ToLower(strings.TrimSpace(catalog))]
	if !ok {
		return TargetCapabilities{}, false
	}
	caps, ok := cat.Models[strings.ToLower(strings.TrimSpace(model))]
	if !ok {
		return TargetCapabilities{}, false
	}
	return TargetCapabilities{Model: caps, ServerToolTypePrefixes: cat.ServerToolTypePrefixes}, true
}

// CapabilityCatalogResolved returns the provider's capability catalog name, or
// "" when it has none or names a catalog that is not loaded. Runtime code must
// branch on this, never on the raw field.
func (p UpstreamProvider) CapabilityCatalogResolved() string {
	name := strings.ToLower(strings.TrimSpace(p.CapabilityCatalog))
	if name == "" || !KnownCapabilityCatalog(name) {
		return ""
	}
	return name
}

// ValidateCapabilityCatalog refuses a catalog name that is not loaded, so the
// admin write path cannot store a setting that would silently do nothing.
func (p UpstreamProvider) ValidateCapabilityCatalog() error {
	name := strings.TrimSpace(p.CapabilityCatalog)
	if name == "" || KnownCapabilityCatalog(name) {
		return nil
	}
	return fmt.Errorf("provider %q: capabilityCatalog %q is not a known catalog", p.Name, name)
}
