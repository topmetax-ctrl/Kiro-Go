package apikey

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Bounds for a key's model list. A route name is short; the caps only stop a
// malformed admin payload from bloating every key lookup.
const (
	maxAllowedModels     = 500
	maxAllowedModelBytes = 256
)

// metadataAllowedModels is the api_keys.metadata JSON field that holds the list.
const metadataAllowedModels = "allowedModels"

// ModelAllowed reports whether a key limited to allowed may call model. An empty
// list allows every model. Matching is exact after trimming, the same rule the
// forwarding routes use, so a name the router would not match is not granted
// through some looser spelling either.
func ModelAllowed(allowed []string, model string) bool {
	if len(allowed) == 0 {
		return true
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	for _, m := range allowed {
		if m == model {
			return true
		}
	}
	return false
}

// NormalizeAllowedModels trims, drops blanks, de-duplicates and sorts the list.
// It returns nil for an empty result so "no restriction" has one representation.
func NormalizeAllowedModels(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		m := strings.TrimSpace(raw)
		if m == "" || seen[m] {
			continue
		}
		if len(m) > maxAllowedModelBytes {
			return nil, fmt.Errorf("%w: model name longer than %d bytes", ErrInvalidInput, maxAllowedModelBytes)
		}
		seen[m] = true
		out = append(out, m)
	}
	if len(out) > maxAllowedModels {
		return nil, fmt.Errorf("%w: more than %d allowed models", ErrInvalidInput, maxAllowedModels)
	}
	if len(out) == 0 {
		return nil, nil
	}
	sort.Strings(out)
	return out, nil
}

// decodeMetadata parses the api_keys.metadata column. Unknown fields are kept so
// a rewrite of one field never drops another.
func decodeMetadata(raw string) (map[string]json.RawMessage, error) {
	meta := map[string]json.RawMessage{}
	if strings.TrimSpace(raw) == "" {
		return meta, nil
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return nil, err
	}
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	return meta, nil
}

// allowedModelsFromMetadata reads the model list out of the metadata column.
// A column that does not parse is an error rather than "no restriction": the
// list exists to deny access, so it must not fail open.
func allowedModelsFromMetadata(raw string) ([]string, error) {
	meta, err := decodeMetadata(raw)
	if err != nil {
		return nil, err
	}
	v, ok := meta[metadataAllowedModels]
	if !ok {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(v, &list); err != nil {
		return nil, err
	}
	return NormalizeAllowedModels(list)
}

// withAllowedModels returns raw metadata with the model list replaced. A nil
// list removes the field.
func withAllowedModels(raw string, list []string) (string, error) {
	meta, err := decodeMetadata(raw)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		delete(meta, metadataAllowedModels)
	} else {
		b, err := json.Marshal(list)
		if err != nil {
			return "", err
		}
		meta[metadataAllowedModels] = b
	}
	out, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
