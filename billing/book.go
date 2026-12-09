// Package billing turns token usage into charged credits using a price book
// that the administrator edits. It is pure domain code: no I/O, no HTTP, no
// SQL. The store keeps versions of the book; the proxy asks it for quotes.
//
// One credit is the smallest billing unit. A model's price is a multiplier
// applied to per-kind token weights:
//
//	credits = ceil(multiplier × Σ tokens[kind] × weight[kind])
//
// so the administrator can say "Opus costs 2× Sonnet" and "a cached read costs
// a twentieth of a fresh input token" independently.
package billing

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrNoPrice means the price book has no entry for the requested model.
var ErrNoPrice = errors.New("billing: model has no price")

// Limits that keep a book small enough to load on every request path and to
// render on one page.
const (
	MaxModels     = 200
	MaxPackages   = 12
	MaxAliases    = 16
	MaxMultiplier = 10000
	MaxWeight     = 10000
	// MaxAliasLen bounds one alias, like the model name it stands for.
	MaxAliasLen = 160
	// MaxPrice and MaxPackageCredits keep every derived figure (price per
	// million, turn price, package unit price) finite and printable.
	MaxPrice          = 1e12
	MaxPackageCredits = 1_000_000_000_000
	maxTextLen        = 240
	maxShortTextLen   = 80
)

// PerKind holds one number per billable token kind. It is used for weights
// (relative factors), credits per million tokens, and price per million tokens.
type PerKind struct {
	Input        float64 `json:"input"`
	Output       float64 `json:"output"`
	CacheRead    float64 `json:"cacheRead"`
	CacheWrite5m float64 `json:"cacheWrite5m"`
	CacheWrite1h float64 `json:"cacheWrite1h"`
}

func (p PerKind) scale(f float64) PerKind {
	return PerKind{
		Input:        p.Input * f,
		Output:       p.Output * f,
		CacheRead:    p.CacheRead * f,
		CacheWrite5m: p.CacheWrite5m * f,
		CacheWrite1h: p.CacheWrite1h * f,
	}
}

func (p PerKind) maxPromptWeight() float64 {
	m := p.Input
	for _, v := range []float64{p.CacheRead, p.CacheWrite5m, p.CacheWrite1h} {
		if v > m {
			m = v
		}
	}
	return m
}

// ModelPrice is one row of the price book. Model and Aliases are matched
// exactly (after trimming), the same rule forwarding routes and per-key model
// allowlists use, so a name that routes is a name that prices.
type ModelPrice struct {
	Model       string   `json:"model"`
	Aliases     []string `json:"aliases,omitempty"`
	DisplayName string   `json:"displayName,omitempty"`
	Family      string   `json:"family,omitempty"`
	Multiplier  float64  `json:"multiplier"`
	// Weights overrides the book defaults for this model. Nil means defaults.
	Weights     *PerKind `json:"weights,omitempty"`
	Visible     bool     `json:"visible"`
	Badge       string   `json:"badge,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Name returns the label shown to buyers.
func (m ModelPrice) Name() string {
	if s := strings.TrimSpace(m.DisplayName); s != "" {
		return s
	}
	return m.Model
}

// TurnProfile is a typical request, used only to translate prices into
// "about N requests" estimates on the pricing page. It never affects charges.
type TurnProfile struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cacheRead"`
	CacheWrite5m int64 `json:"cacheWrite5m"`
	CacheWrite1h int64 `json:"cacheWrite1h"`
}

// Package is a credit bundle offered for sale on the pricing page.
type Package struct {
	Name      string  `json:"name"`
	Credits   int64   `json:"credits"`
	Price     float64 `json:"price"`
	Highlight bool    `json:"highlight,omitempty"`
	Note      string  `json:"note,omitempty"`
}

// Book is a complete, immutable-once-saved price list. Version and UpdatedAt
// are assigned by the store; every save produces a new version so a recorded
// charge can always be explained by the book that produced it.
type Book struct {
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Published controls whether the public pricing page and API show the book.
	Published bool   `json:"published"`
	Currency  string `json:"currency"`
	UnitName  string `json:"unitName"`
	// UnitPrice is the list price of one million credits in Currency.
	UnitPrice   float64      `json:"unitPrice"`
	Defaults    PerKind      `json:"defaults"`
	TypicalTurn TurnProfile  `json:"typicalTurn"`
	Models      []ModelPrice `json:"models"`
	Packages    []Package    `json:"packages,omitempty"`

	index map[string]int
}

// Prepare normalizes text fields and builds the lookup index. Call it once
// before sharing the book across goroutines; Catalog.Set does.
func (b *Book) Prepare() {
	b.Currency = strings.ToUpper(strings.TrimSpace(b.Currency))
	b.UnitName = strings.TrimSpace(b.UnitName)
	b.index = make(map[string]int, len(b.Models)*2)
	for i := range b.Models {
		m := &b.Models[i]
		m.Model = strings.TrimSpace(m.Model)
		m.DisplayName = strings.TrimSpace(m.DisplayName)
		m.Family = strings.TrimSpace(m.Family)
		m.Badge = strings.TrimSpace(m.Badge)
		m.Description = strings.TrimSpace(m.Description)
		aliases := m.Aliases[:0:0]
		for _, a := range m.Aliases {
			if a = strings.TrimSpace(a); a != "" {
				aliases = append(aliases, a)
			}
		}
		m.Aliases = aliases
		if _, dup := b.index[m.Model]; !dup && m.Model != "" {
			b.index[m.Model] = i
		}
		for _, a := range m.Aliases {
			if _, dup := b.index[a]; !dup {
				b.index[a] = i
			}
		}
	}
	for i := range b.Packages {
		b.Packages[i].Name = strings.TrimSpace(b.Packages[i].Name)
		b.Packages[i].Note = strings.TrimSpace(b.Packages[i].Note)
	}
}

// Lookup finds the price row for a client model name.
func (b *Book) Lookup(model string) (ModelPrice, bool) {
	if b == nil {
		return ModelPrice{}, false
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return ModelPrice{}, false
	}
	if b.index != nil {
		if i, ok := b.index[model]; ok {
			return b.Models[i], true
		}
		return ModelPrice{}, false
	}
	for _, m := range b.Models {
		if strings.TrimSpace(m.Model) == model {
			return m, true
		}
		for _, a := range m.Aliases {
			if strings.TrimSpace(a) == model {
				return m, true
			}
		}
	}
	return ModelPrice{}, false
}

// WeightsFor returns the effective per-kind weights for a model row.
func (b *Book) WeightsFor(m ModelPrice) PerKind {
	if m.Weights != nil {
		return *m.Weights
	}
	return b.Defaults
}

// FieldError names the offending field with a JSON-path-like location so an
// editor can highlight it, e.g. "models[3].multiplier". Code and Args let a
// client show the message in its own language (Args fill {0}, {1}, ... in
// order); Message is the English fallback.
type FieldError struct {
	Field   string        `json:"field"`
	Code    string        `json:"code,omitempty"`
	Args    []interface{} `json:"args,omitempty"`
	Message string        `json:"message"`
}

// Field error codes. They are part of the admin API contract: the admin UI
// translates each one, so rename only together with its locale keys.
const (
	CodeRequired       = "required"
	CodeCurrency       = "currency_code"
	CodeLength         = "length_range" // args: min, max
	CodeTooLong        = "too_long"     // args: max
	CodeTooMany        = "too_many"     // args: max
	CodeNonNegative    = "non_negative"
	CodePositive       = "positive"
	CodeMultiplier     = "multiplier_range" // args: max
	CodeWeightRange    = "weight_range"     // args: min, max
	CodeWeightsAllZero = "weights_all_zero"
	CodeDuplicate      = "duplicate" // args: name, field that already uses it
	CodeNoModels       = "no_models"
	CodeMaxValue       = "max_value" // args: max
	// CodeInvalidJSON marks a request body that is not a JSON object of the
	// expected shape; the message carries the parser's own explanation.
	CodeInvalidJSON = "invalid_json"
)

// ValidationError lists every problem found in a book.
type ValidationError struct {
	Fields []FieldError `json:"fields"`
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Fields) == 0 {
		return "billing: invalid price book"
	}
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		parts = append(parts, f.Field+": "+f.Message)
	}
	return "billing: invalid price book: " + strings.Join(parts, "; ")
}

// Validate reports every problem in the book, or nil when it can be saved.
func (b *Book) Validate() error {
	var errs []FieldError
	add := func(field, code, format string, args ...interface{}) {
		errs = append(errs, FieldError{Field: field, Code: code, Args: args, Message: fmt.Sprintf(format, args...)})
	}
	cur := strings.TrimSpace(b.Currency)
	if len(cur) != 3 {
		add("currency", CodeCurrency, "must be a 3-letter currency code")
	}
	if n := strings.TrimSpace(b.UnitName); n == "" || len(n) > 24 {
		add("unitName", CodeLength, "must be %d-%d characters", 1, 24)
	}
	if b.UnitPrice < 0 || math.IsNaN(b.UnitPrice) {
		add("unitPrice", CodeNonNegative, "must be zero or more")
	} else if b.UnitPrice > MaxPrice {
		add("unitPrice", CodeMaxValue, "must be at most %d", int64(MaxPrice))
	}
	validWeights("defaults", b.Defaults, add)
	t := b.TypicalTurn
	if t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite5m < 0 || t.CacheWrite1h < 0 {
		add("typicalTurn", CodeNonNegative, "token counts must be zero or more")
	}
	if len(b.Models) == 0 {
		add("models", CodeNoModels, "add at least one model")
	}
	if len(b.Models) > MaxModels {
		add("models", CodeTooMany, "at most %d models", MaxModels)
	}
	seen := map[string]string{}
	claim := func(name, field string) {
		if prev, dup := seen[name]; dup {
			add(field, CodeDuplicate, "%q is already used by %s", name, prev)
			return
		}
		seen[name] = field
	}
	for i, m := range b.Models {
		p := fmt.Sprintf("models[%d]", i)
		name := strings.TrimSpace(m.Model)
		if name == "" {
			add(p+".model", CodeRequired, "model name is required")
		} else if len(name) > maxShortTextLen*2 {
			add(p+".model", CodeTooLong, "model name is at most %d characters", maxShortTextLen*2)
		} else {
			claim(name, p+".model")
		}
		if len(m.Aliases) > MaxAliases {
			add(p+".aliases", CodeTooMany, "at most %d aliases", MaxAliases)
		}
		for j, a := range m.Aliases {
			field := fmt.Sprintf("%s.aliases[%d]", p, j)
			if a = strings.TrimSpace(a); len(a) > MaxAliasLen {
				add(field, CodeTooLong, "at most %d characters", MaxAliasLen)
			} else if a != "" {
				claim(a, field)
			}
		}
		if !(m.Multiplier > 0) || m.Multiplier > MaxMultiplier {
			add(p+".multiplier", CodeMultiplier, "must be greater than 0 and at most %d", MaxMultiplier)
		}
		if m.Weights != nil {
			validWeights(p+".weights", *m.Weights, add)
		}
		if len(m.DisplayName) > maxShortTextLen {
			add(p+".displayName", CodeTooLong, "at most %d characters", maxShortTextLen)
		}
		if len(m.Family) > maxShortTextLen {
			add(p+".family", CodeTooLong, "at most %d characters", maxShortTextLen)
		}
		if len(m.Badge) > 40 {
			add(p+".badge", CodeTooLong, "at most %d characters", 40)
		}
		if len(m.Description) > maxTextLen {
			add(p+".description", CodeTooLong, "at most %d characters", maxTextLen)
		}
	}
	if len(b.Packages) > MaxPackages {
		add("packages", CodeTooMany, "at most %d packages", MaxPackages)
	}
	// Packages are keyed by name (the price history pairs them that way), and
	// two that differ only in case would look the same to a buyer.
	packageNames := map[string]string{}
	for i, pk := range b.Packages {
		p := fmt.Sprintf("packages[%d]", i)
		if n := strings.TrimSpace(pk.Name); n == "" || len(n) > 40 {
			add(p+".name", CodeLength, "must be %d-%d characters", 1, 40)
		} else if prev, dup := packageNames[strings.ToLower(n)]; dup {
			add(p+".name", CodeDuplicate, "%q is already used by %s", n, prev)
		} else {
			packageNames[strings.ToLower(n)] = p + ".name"
		}
		if pk.Credits <= 0 {
			add(p+".credits", CodePositive, "must be greater than 0")
		} else if pk.Credits > MaxPackageCredits {
			add(p+".credits", CodeMaxValue, "must be at most %d", int64(MaxPackageCredits))
		}
		if pk.Price < 0 || math.IsNaN(pk.Price) {
			add(p+".price", CodeNonNegative, "must be zero or more")
		} else if pk.Price > MaxPrice {
			add(p+".price", CodeMaxValue, "must be at most %d", int64(MaxPrice))
		}
		if len(pk.Note) > maxShortTextLen {
			add(p+".note", CodeTooLong, "at most %d characters", maxShortTextLen)
		}
	}
	if len(errs) > 0 {
		return &ValidationError{Fields: errs}
	}
	return nil
}

func validWeights(field string, w PerKind, add func(string, string, string, ...interface{})) {
	check := func(name string, v float64) {
		if v < 0 || v > MaxWeight || v != v {
			add(field+"."+name, CodeWeightRange, "must be between %d and %d", 0, MaxWeight)
		}
	}
	check("input", w.Input)
	check("output", w.Output)
	check("cacheRead", w.CacheRead)
	check("cacheWrite5m", w.CacheWrite5m)
	check("cacheWrite1h", w.CacheWrite1h)
	if w.Input == 0 && w.Output == 0 && w.CacheRead == 0 && w.CacheWrite5m == 0 && w.CacheWrite1h == 0 {
		add(field, CodeWeightsAllZero, "at least one weight must be greater than 0")
	}
}

// Clone returns a deep copy, safe to mutate.
func (b *Book) Clone() Book {
	c := *b
	c.index = nil
	c.Models = make([]ModelPrice, len(b.Models))
	for i, m := range b.Models {
		m.Aliases = append([]string(nil), m.Aliases...)
		if m.Weights != nil {
			w := *m.Weights
			m.Weights = &w
		}
		c.Models[i] = m
	}
	c.Packages = append([]Package(nil), b.Packages...)
	return c
}
