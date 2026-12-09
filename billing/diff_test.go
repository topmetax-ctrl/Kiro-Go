package billing

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

// diffBooks returns two prepared copies of b, the second changed by edit.
func diffBooks(b Book, edit func(*Book)) (*Book, *Book) {
	base := b.Clone()
	next := b.Clone()
	if edit != nil {
		edit(&next)
	}
	base.Prepare()
	next.Prepare()
	return &base, &next
}

func TestDiffListsEveryChangeInContractOrder(t *testing.T) {
	cases := []struct {
		name string
		book Book
		edit func(*Book)
		want []Change
	}{
		{
			name: "unchanged books",
			book: Default(),
			want: []Change{},
		},
		{
			name: "reordered aliases route the same names",
			book: func() Book {
				b := testBook()
				b.Models[1].Aliases = []string{"a", "b"}
				return b
			}(),
			edit: func(b *Book) {
				b.Models[1].Aliases = []string{"b", "a"}
			},
			want: []Change{},
		},
		{
			name: "aliases are compared as lists of names",
			book: testBook(),
			edit: func(b *Book) {
				b.Models[1].Aliases = []string{"b", "opus-thinking"}
			},
			want: []Change{{Scope: ScopeModel, Key: "opus", Field: "aliases", Kind: ChangeChanged,
				Before: []string{"opus-thinking"}, After: []string{"b", "opus-thinking"}}},
		},
		{
			name: "book fields",
			book: testBook(),
			edit: func(b *Book) {
				b.TypicalTurn.CacheWrite1h = 500
				b.UnitPrice = 5000
				b.Published = true
				b.Currency = "usd"
				b.UnitName = "token"
				b.TypicalTurn.Input = 10
			},
			want: []Change{
				{Scope: ScopeBook, Field: "published", Kind: ChangeChanged, Before: false, After: true},
				{Scope: ScopeBook, Field: "currency", Kind: ChangeChanged, Before: "VND", After: "USD"},
				{Scope: ScopeBook, Field: "unitName", Kind: ChangeChanged, Before: "credit", After: "token"},
				{Scope: ScopeBook, Field: "unitPrice", Kind: ChangeChanged, Before: 4400.0, After: 5000.0},
				{Scope: ScopeBook, Field: "typicalTurn.input", Kind: ChangeChanged, Before: int64(0), After: int64(10)},
				{Scope: ScopeBook, Field: "typicalTurn.cacheWrite1h", Kind: ChangeChanged, Before: int64(0), After: int64(500)},
			},
		},
		{
			// sonnet and hidden inherit the defaults; opus has its own weights.
			name: "defaults change shows on the book and on inheriting models",
			book: testBook(),
			edit: func(b *Book) {
				b.Defaults.CacheRead = 0.2
				b.Defaults.Output = 4
			},
			want: []Change{
				{Scope: ScopeBook, Field: "defaults.output", Kind: ChangeChanged, Before: 5.0, After: 4.0},
				{Scope: ScopeBook, Field: "defaults.cacheRead", Kind: ChangeChanged, Before: 0.1, After: 0.2},
				{Scope: ScopeModel, Key: "sonnet", Field: "weights.output", Kind: ChangeChanged, Before: 5.0, After: 4.0},
				{Scope: ScopeModel, Key: "sonnet", Field: "weights.cacheRead", Kind: ChangeChanged, Before: 0.1, After: 0.2},
				{Scope: ScopeModel, Key: "hidden", Field: "weights.output", Kind: ChangeChanged, Before: 5.0, After: 4.0},
				{Scope: ScopeModel, Key: "hidden", Field: "weights.cacheRead", Kind: ChangeChanged, Before: 0.1, After: 0.2},
			},
		},
		{
			name: "an override equal to the defaults bills the same",
			book: testBook(),
			edit: func(b *Book) {
				w := b.Defaults
				b.Models[0].Weights = &w
			},
			want: []Change{},
		},
		{
			name: "model fields",
			book: testBook(),
			edit: func(b *Book) {
				m := &b.Models[1]
				m.Description = "smart"
				m.Badge = "new"
				m.Visible = false
				m.Aliases = nil
				m.Weights.CacheWrite1h = 3
				m.Weights.Input = 2
				m.Multiplier = 2.5
				m.Family = "Opus"
				m.DisplayName = "Opus"
			},
			want: []Change{
				{Scope: ScopeModel, Key: "opus", Field: "displayName", Kind: ChangeChanged, Before: "", After: "Opus"},
				{Scope: ScopeModel, Key: "opus", Field: "family", Kind: ChangeChanged, Before: "", After: "Opus"},
				{Scope: ScopeModel, Key: "opus", Field: "multiplier", Kind: ChangeChanged, Before: 2.0, After: 2.5},
				{Scope: ScopeModel, Key: "opus", Field: "weights.input", Kind: ChangeChanged, Before: 1.0, After: 2.0},
				{Scope: ScopeModel, Key: "opus", Field: "weights.cacheWrite1h", Kind: ChangeChanged, Before: 2.0, After: 3.0},
				{Scope: ScopeModel, Key: "opus", Field: "aliases", Kind: ChangeChanged, Before: []string{"opus-thinking"}, After: []string{}},
				{Scope: ScopeModel, Key: "opus", Field: "visible", Kind: ChangeChanged, Before: true, After: false},
				{Scope: ScopeModel, Key: "opus", Field: "badge", Kind: ChangeChanged, Before: "", After: "new"},
				{Scope: ScopeModel, Key: "opus", Field: "description", Kind: ChangeChanged, Before: "", After: "smart"},
			},
		},
		{
			// New rows keep the new book's order; removed rows follow in the
			// old book's order.
			name: "models added and removed",
			book: testBook(),
			edit: func(b *Book) {
				b.Models = []ModelPrice{
					{Model: "x-new", Multiplier: 1, Visible: true},
					b.Models[1],
					{Model: "a-new", Multiplier: 1, Visible: true},
				}
			},
			want: []Change{
				{Scope: ScopeModel, Key: "x-new", Kind: ChangeAdded},
				{Scope: ScopeModel, Key: "a-new", Kind: ChangeAdded},
				{Scope: ScopeModel, Key: "sonnet", Kind: ChangeRemoved},
				{Scope: ScopeModel, Key: "hidden", Kind: ChangeRemoved},
			},
		},
		{
			name: "packages changed, added and removed",
			book: Default(),
			edit: func(b *Book) {
				b.Packages = []Package{
					{Name: "Pro", Credits: 60_000_000, Price: 200_000, Note: "best value"},
					{Name: "Max", Credits: 500_000_000, Price: 1_800_000},
					b.Packages[0],
				}
			},
			want: []Change{
				{Scope: ScopePackage, Key: "Pro", Field: "credits", Kind: ChangeChanged, Before: int64(50_000_000), After: int64(60_000_000)},
				{Scope: ScopePackage, Key: "Pro", Field: "price", Kind: ChangeChanged, Before: 210_000.0, After: 200_000.0},
				{Scope: ScopePackage, Key: "Pro", Field: "highlight", Kind: ChangeChanged, Before: true, After: false},
				{Scope: ScopePackage, Key: "Pro", Field: "note", Kind: ChangeChanged, Before: "", After: "best value"},
				{Scope: ScopePackage, Key: "Max", Kind: ChangeAdded},
				{Scope: ScopePackage, Key: "Team", Kind: ChangeRemoved},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base, next := diffBooks(c.book, c.edit)
			got := Diff(base, next)
			if got == nil {
				t.Fatal("Diff must return an empty list, not nil")
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("changes:\n got %#v\nwant %#v", got, c.want)
			}
		})
	}
}

func TestDiffFirstVersionHasNoChanges(t *testing.T) {
	next := Default()
	next.Prepare()
	if got := Diff(nil, &next); got == nil || len(got) != 0 {
		t.Fatalf("first version: %#v", got)
	}
	rows := TurnCosts(nil, &next)
	if len(rows) != len(next.Models) {
		t.Fatalf("first version prices every model: %d rows", len(rows))
	}
	for i, r := range rows {
		if r.Model != next.Models[i].Model || r.BeforeCredits != nil || r.BeforePrice != nil || r.DeltaPct != nil {
			t.Fatalf("row %d: %+v", i, r)
		}
		if r.AfterCredits == nil || r.AfterPrice == nil || r.Currency != "VND" || r.BeforeCurrency != nil || r.AfterCurrency == nil || *r.AfterCurrency != "VND" {
			t.Fatalf("row %d has no new price: %+v", i, r)
		}
	}
}

// The seed's Fable fix, measured against the book that priced a Fable cache
// read at a quarter of Opus's weight, is the example the admin history shows.
func TestTurnCostsPriceBothVersionsAndTheChange(t *testing.T) {
	base, next := diffBooks(Default(), nil)
	for i := range base.Models {
		if base.Models[i].Model == "claude-fable-5-2" {
			w := *base.Models[i].Weights
			w.CacheRead = 0.025
			base.Models[i].Weights = &w
		}
	}
	changes := Diff(base, next)
	want := []Change{{Scope: ScopeModel, Key: "claude-fable-5-2", Field: "weights.cacheRead", Kind: ChangeChanged, Before: 0.025, After: 0.05}}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes %#v", changes)
	}
	rows := TurnCosts(base, next)
	var fable, opus TurnCost
	for _, r := range rows {
		switch r.Model {
		case "claude-fable-5-2":
			fable = r
		case "claude-opus-5-5":
			opus = r
		}
	}
	if fable.DisplayName != "Claude Fable 5.2" || fable.Currency != "VND" ||
		*fable.BeforeCredits != 157800 || *fable.AfterCredits != 193600 ||
		math.Abs(*fable.BeforePrice-694.32) > 1e-9 || math.Abs(*fable.AfterPrice-851.84) > 1e-9 ||
		fable.DeltaPct == nil || *fable.DeltaPct != 22.69 {
		t.Fatalf("fable row %+v", fable)
	}
	if opus.DeltaPct == nil || *opus.DeltaPct != 0 || *opus.BeforeCredits != *opus.AfterCredits {
		t.Fatalf("an unchanged model keeps its price: %+v", opus)
	}
}

func TestTurnCostsNullRules(t *testing.T) {
	base, next := diffBooks(testBook(), func(b *Book) {
		b.Models = append(b.Models[1:], ModelPrice{Model: "new", DisplayName: "New", Multiplier: 1, Visible: true})
		b.TypicalTurn = TurnProfile{Input: 1000}
	})
	base.TypicalTurn = TurnProfile{Input: 1000}
	base.UnitPrice = 0
	rows := TurnCosts(base, next)
	order := make([]string, 0, len(rows))
	byModel := map[string]TurnCost{}
	for _, r := range rows {
		order = append(order, r.Model)
		byModel[r.Model] = r
	}
	if strings.Join(order, ",") != "opus,hidden,new,sonnet" {
		t.Fatalf("rows must follow the change order: %v", order)
	}
	if r := byModel["new"]; r.BeforeCredits != nil || r.BeforePrice != nil || r.AfterCredits == nil || *r.AfterCredits != 1000 || r.DeltaPct != nil || r.DisplayName != "New" {
		t.Fatalf("new model %+v", r)
	}
	if r := byModel["sonnet"]; r.AfterCredits != nil || r.AfterPrice != nil || r.BeforeCredits == nil || *r.BeforeCredits != 1000 || r.DeltaPct != nil {
		t.Fatalf("removed model %+v", r)
	}
	// The old list price was 0, so there is no percentage to report.
	if r := byModel["opus"]; r.BeforePrice == nil || *r.BeforePrice != 0 || r.AfterPrice == nil || *r.AfterPrice == 0 || r.DeltaPct != nil {
		t.Fatalf("free before %+v", r)
	}

	if r := byModel["sonnet"]; r.BeforeCurrency == nil || *r.BeforeCurrency != "VND" || r.AfterCurrency != nil || r.Currency != "VND" {
		t.Fatalf("removed model currencies %+v", r)
	}
	if r := byModel["new"]; r.BeforeCurrency != nil || r.AfterCurrency == nil || *r.AfterCurrency != "VND" {
		t.Fatalf("new model currencies %+v", r)
	}

	// Prices in different currencies are not comparable, and each side names
	// its own currency so the old price is never shown with the new symbol.
	base, next = diffBooks(testBook(), func(b *Book) { b.Currency = "USD"; b.UnitPrice = 1 })
	base.TypicalTurn, next.TypicalTurn = TurnProfile{Input: 1000}, TurnProfile{Input: 1000}
	for _, r := range TurnCosts(base, next) {
		if r.DeltaPct != nil || r.Currency != "USD" ||
			r.BeforeCurrency == nil || *r.BeforeCurrency != "VND" || r.AfterCurrency == nil || *r.AfterCurrency != "USD" {
			t.Fatalf("currency change %+v", r)
		}
		if r.Model == "sonnet" && (*r.BeforePrice != 4.4 || *r.AfterPrice != 0.001) {
			t.Fatalf("each side is priced in its own currency: %+v", r)
		}
	}
	if rows := TurnCosts(base, nil); rows == nil || len(rows) != 0 {
		t.Fatalf("no book: %#v", rows)
	}
}

// Added and removed rows encode their empty field and both values as JSON
// null; turn costs encode missing sides as null too.
func TestDiffEncodesNullsForMissingSides(t *testing.T) {
	base, next := diffBooks(testBook(), func(b *Book) {
		b.Models = append(b.Models[:2], ModelPrice{Model: "new", Multiplier: 1, Visible: true})
	})
	raw, err := json.Marshal(map[string]interface{}{"changes": Diff(base, next), "turnCost": TurnCosts(base, next)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{"scope":"model","key":"new","field":"","kind":"added","before":null,"after":null}`,
		`{"scope":"model","key":"hidden","field":"","kind":"removed","before":null,"after":null}`,
		`"model":"new","displayName":"new","beforeCredits":null,"afterCredits":0,"beforePrice":null,"afterPrice":0,"beforeCurrency":null,"afterCurrency":"VND","deltaPct":null`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
}

// Fable 5.2 is exactly twice Opus 5.5 on every token kind and on the typical
// request, and Haiku 5.5 is priced at its long-prompt list rate.
func TestDefaultFableIsTwiceOpus(t *testing.T) {
	b := Default()
	b.Prepare()
	models := map[string]PublicModel{}
	for _, m := range b.Public(true).Models {
		models[m.Model] = m
	}
	opus, fable := models["claude-opus-5-5"], models["claude-fable-5-2"]
	if opus.TurnCredits != 96800 || fable.TurnCredits != 2*opus.TurnCredits {
		t.Fatalf("turn credits: opus %d fable %d", opus.TurnCredits, fable.TurnCredits)
	}
	if math.Abs(fable.TurnPrice-851.84) > 1e-9 || math.Abs(fable.TurnPrice-2*opus.TurnPrice) > 1e-9 {
		t.Fatalf("turn price: opus %v fable %v", opus.TurnPrice, fable.TurnPrice)
	}
	o, f := opus.CreditsPerMillion, fable.CreditsPerMillion
	if f != o.scale(2) {
		t.Fatalf("per-kind credits: opus %+v fable %+v", o, f)
	}
	if m, ok := b.Lookup("claude-haiku-5-5"); !ok || m.Multiplier != 0.25 {
		t.Fatalf("haiku %+v", m)
	}
}

// A price drop too small to show rounds to zero, never to -0.
func TestTurnCostsNeverReportNegativeZero(t *testing.T) {
	base, next := diffBooks(Default(), func(b *Book) { b.UnitPrice = 4399.9999 })
	for _, r := range TurnCosts(base, next) {
		if r.DeltaPct == nil || *r.DeltaPct != 0 || math.Signbit(*r.DeltaPct) {
			t.Fatalf("%s: deltaPct %v", r.Model, r.DeltaPct)
		}
	}
	raw, _ := json.Marshal(TurnCosts(base, next))
	if strings.Contains(string(raw), "-0") {
		t.Fatalf("negative zero in %s", raw)
	}
}

// Packages are keyed by name, so two with the same name (ignoring case and
// surrounding spaces) are refused instead of hiding one from the history.
func TestValidateRefusesDuplicatePackageNames(t *testing.T) {
	b := Default()
	b.Packages = append(b.Packages, Package{Name: " pro ", Credits: 1, Price: 1}, Package{Name: "Max", Credits: 1, Price: 1})
	var ve *ValidationError
	if err := b.Validate(); !errors.As(err, &ve) {
		t.Fatalf("want a validation error, got %v", err)
	}
	if len(ve.Fields) != 1 {
		t.Fatalf("fields %+v", ve.Fields)
	}
	f := ve.Fields[0]
	if f.Field != "packages[3].name" || f.Code != CodeDuplicate || len(f.Args) != 2 || f.Args[0] != "pro" || f.Args[1] != "packages[1].name" {
		t.Fatalf("duplicate package error %+v", f)
	}
}
