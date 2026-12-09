package billing

import (
	"math"
	"slices"
)

// Change scopes: what part of the book a Change is about.
const (
	ScopeBook    = "book"
	ScopeModel   = "model"
	ScopePackage = "package"
)

// Change kinds. Added and removed rows carry no field and no values.
const (
	ChangeChanged = "changed"
	ChangeAdded   = "added"
	ChangeRemoved = "removed"
)

// Change is one difference between two versions of the book, in a shape the
// admin history can render without knowing the book's structure.
//
// Key is "" for the book itself, the model id for a model row and the package
// name for a package. Field is a dotted path inside that row, such as
// "unitPrice" or "weights.cacheRead", and is "" for added and removed rows.
type Change struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
	Field string `json:"field"`
	Kind  string `json:"kind"`
	// Before and After hold the field's value on each side: a float64, bool,
	// int64, string or []string depending on the field. A field's values
	// differ in type, and the client renders them as JSON, so they are kept
	// as plain values rather than one Go type per field. Both are nil for
	// added and removed rows.
	Before interface{} `json:"before"`
	After  interface{} `json:"after"`
}

// TurnCost prices the book's typical request on one model in both versions,
// so the administrator sees what an edit does to a real request.
//
// The Before fields are nil when the model is new and the After fields nil
// when it was removed. Each side's price is in that side's own currency.
// DeltaPct is the price change in percent, rounded to two decimals; it is nil
// when either side is missing, when the old price is zero, or when the two
// versions use different currencies.
type TurnCost struct {
	Model          string   `json:"model"`
	DisplayName    string   `json:"displayName"`
	BeforeCredits  *int64   `json:"beforeCredits"`
	AfterCredits   *int64   `json:"afterCredits"`
	BeforePrice    *float64 `json:"beforePrice"`
	AfterPrice     *float64 `json:"afterPrice"`
	BeforeCurrency *string  `json:"beforeCurrency"`
	AfterCurrency  *string  `json:"afterCurrency"`
	DeltaPct       *float64 `json:"deltaPct"`
	// Currency is kept for older clients: the newer version's currency, or
	// the older one's for a model that was removed.
	Currency string `json:"currency"`
}

// Diff lists every difference from base to next, in a fixed order: book
// fields, then model rows, then packages. Model rows follow next's order, with
// removed models after them in base's order; packages likewise, keyed by name.
// Model weights are the effective ones (Book.WeightsFor), so a change to the
// book defaults also shows on every model that inherits them.
//
// A nil base (the first version) has nothing to compare and yields no changes.
// The result is never nil.
func Diff(base, next *Book) []Change {
	out := []Change{}
	if base == nil || next == nil {
		return out
	}
	out = diffBook(out, base, next)
	for _, p := range pairModels(base, next) {
		switch {
		case p.before == nil:
			out = append(out, Change{Scope: ScopeModel, Key: p.key, Kind: ChangeAdded})
		case p.after == nil:
			out = append(out, Change{Scope: ScopeModel, Key: p.key, Kind: ChangeRemoved})
		default:
			out = diffModel(out, base, next, *p.before, *p.after)
		}
	}
	for _, p := range pairRows(base.Packages, next.Packages, packageName) {
		switch {
		case p.before == nil:
			out = append(out, Change{Scope: ScopePackage, Key: p.key, Kind: ChangeAdded})
		case p.after == nil:
			out = append(out, Change{Scope: ScopePackage, Key: p.key, Kind: ChangeRemoved})
		default:
			out = diffPackage(out, *p.before, *p.after)
		}
	}
	return out
}

// TurnCosts prices each book's own typical request on every model present in
// either book, in Diff's model order. Each side uses its own book's unit
// price, typical turn and weights, through Book.Public, the same read model
// the pricing page shows. A nil base marks every model as new. The result is
// never nil.
func TurnCosts(base, next *Book) []TurnCost {
	out := []TurnCost{}
	if next == nil {
		return out
	}
	after := publicByModel(next)
	before := map[string]PublicModel{}
	if base != nil {
		before = publicByModel(base)
	}
	sameCurrency := base != nil && base.Currency == next.Currency
	for _, p := range pairModels(base, next) {
		row := TurnCost{Model: p.key, Currency: next.Currency}
		if pm, ok := before[p.key]; ok {
			credits, price, cur := pm.TurnCredits, pm.TurnPrice, base.Currency
			row.BeforeCredits, row.BeforePrice, row.BeforeCurrency = &credits, &price, &cur
			row.DisplayName = pm.DisplayName
			row.Currency = base.Currency
		}
		if pm, ok := after[p.key]; ok {
			credits, price, cur := pm.TurnCredits, pm.TurnPrice, next.Currency
			row.AfterCredits, row.AfterPrice, row.AfterCurrency = &credits, &price, &cur
			row.DisplayName = pm.DisplayName
			row.Currency = next.Currency
		}
		if row.BeforePrice != nil && row.AfterPrice != nil && *row.BeforePrice != 0 && sameCurrency {
			pct := math.Round((*row.AfterPrice-*row.BeforePrice) / *row.BeforePrice * 1e4) / 100
			if pct == 0 {
				pct = 0 // a tiny drop rounds to -0; report it as no change
			}
			row.DeltaPct = &pct
		}
		out = append(out, row)
	}
	return out
}

func publicByModel(b *Book) map[string]PublicModel {
	pub := b.Public(true)
	out := make(map[string]PublicModel, len(pub.Models))
	for _, pm := range pub.Models {
		if _, dup := out[pm.Model]; !dup {
			out[pm.Model] = pm
		}
	}
	return out
}

// diffAppend records one field when its value differs.
func diffAppend[T comparable](out []Change, scope, key, field string, before, after T) []Change {
	if before == after {
		return out
	}
	return append(out, Change{Scope: scope, Key: key, Field: field, Kind: ChangeChanged, Before: before, After: after})
}

func diffPerKind(out []Change, scope, key, prefix string, before, after PerKind) []Change {
	out = diffAppend(out, scope, key, prefix+".input", before.Input, after.Input)
	out = diffAppend(out, scope, key, prefix+".output", before.Output, after.Output)
	out = diffAppend(out, scope, key, prefix+".cacheRead", before.CacheRead, after.CacheRead)
	out = diffAppend(out, scope, key, prefix+".cacheWrite5m", before.CacheWrite5m, after.CacheWrite5m)
	return diffAppend(out, scope, key, prefix+".cacheWrite1h", before.CacheWrite1h, after.CacheWrite1h)
}

func diffBook(out []Change, base, next *Book) []Change {
	out = diffAppend(out, ScopeBook, "", "published", base.Published, next.Published)
	out = diffAppend(out, ScopeBook, "", "currency", base.Currency, next.Currency)
	out = diffAppend(out, ScopeBook, "", "unitName", base.UnitName, next.UnitName)
	out = diffAppend(out, ScopeBook, "", "unitPrice", base.UnitPrice, next.UnitPrice)
	out = diffPerKind(out, ScopeBook, "", "defaults", base.Defaults, next.Defaults)
	bt, nt := base.TypicalTurn, next.TypicalTurn
	out = diffAppend(out, ScopeBook, "", "typicalTurn.input", bt.Input, nt.Input)
	out = diffAppend(out, ScopeBook, "", "typicalTurn.output", bt.Output, nt.Output)
	out = diffAppend(out, ScopeBook, "", "typicalTurn.cacheRead", bt.CacheRead, nt.CacheRead)
	out = diffAppend(out, ScopeBook, "", "typicalTurn.cacheWrite5m", bt.CacheWrite5m, nt.CacheWrite5m)
	return diffAppend(out, ScopeBook, "", "typicalTurn.cacheWrite1h", bt.CacheWrite1h, nt.CacheWrite1h)
}

func diffModel(out []Change, base, next *Book, before, after ModelPrice) []Change {
	key := after.Model
	out = diffAppend(out, ScopeModel, key, "displayName", before.DisplayName, after.DisplayName)
	out = diffAppend(out, ScopeModel, key, "family", before.Family, after.Family)
	out = diffAppend(out, ScopeModel, key, "multiplier", before.Multiplier, after.Multiplier)
	out = diffPerKind(out, ScopeModel, key, "weights", base.WeightsFor(before), next.WeightsFor(after))
	if !sameAliases(before.Aliases, after.Aliases) {
		out = append(out, Change{Scope: ScopeModel, Key: key, Field: "aliases", Kind: ChangeChanged,
			Before: aliasList(before.Aliases), After: aliasList(after.Aliases)})
	}
	out = diffAppend(out, ScopeModel, key, "visible", before.Visible, after.Visible)
	out = diffAppend(out, ScopeModel, key, "badge", before.Badge, after.Badge)
	return diffAppend(out, ScopeModel, key, "description", before.Description, after.Description)
}

func diffPackage(out []Change, before, after Package) []Change {
	key := after.Name
	out = diffAppend(out, ScopePackage, key, "credits", before.Credits, after.Credits)
	out = diffAppend(out, ScopePackage, key, "price", before.Price, after.Price)
	out = diffAppend(out, ScopePackage, key, "highlight", before.Highlight, after.Highlight)
	return diffAppend(out, ScopePackage, key, "note", before.Note, after.Note)
}

// sameAliases compares alias sets: aliases only route names to a row, so
// reordering them changes nothing.
func sameAliases(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// aliasList is a copy that encodes as [] rather than null when empty.
func aliasList(a []string) []string {
	if len(a) == 0 {
		return []string{}
	}
	return slices.Clone(a)
}

// rowPair is one row matched across two versions by its key. before is nil
// for a row only the newer version has, after for one only the older has.
type rowPair[T any] struct {
	key           string
	before, after *T
}

// pairRows matches rows by key: next's rows in order, then the rows only base
// has, in base's order. Validate keeps model ids and package names unique; a
// repeated key in an unvalidated book keeps its first row, the one Lookup
// prices with.
func pairRows[T any](base, next []T, key func(T) string) []rowPair[T] {
	byKey := make(map[string]*T, len(base))
	for i := range base {
		if k := key(base[i]); byKey[k] == nil {
			byKey[k] = &base[i]
		}
	}
	seen := make(map[string]bool, len(next))
	out := make([]rowPair[T], 0, len(next))
	for i := range next {
		k := key(next[i])
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, rowPair[T]{key: k, before: byKey[k], after: &next[i]})
	}
	for i := range base {
		k := key(base[i])
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, rowPair[T]{key: k, before: &base[i]})
	}
	return out
}

func modelID(m ModelPrice) string { return m.Model }

func packageName(p Package) string { return p.Name }

// pairModels pairs model rows by id; a nil base pairs nothing on the old side.
func pairModels(base, next *Book) []rowPair[ModelPrice] {
	var old []ModelPrice
	if base != nil {
		old = base.Models
	}
	return pairRows(old, next.Models, modelID)
}
