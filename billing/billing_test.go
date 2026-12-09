package billing

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

func i64(v int64) *int64 { return &v }

func testBook() Book {
	b := Book{
		Version:   7,
		Currency:  "vnd",
		UnitName:  "credit",
		UnitPrice: 4400,
		Defaults:  PerKind{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite5m: 1.25, CacheWrite1h: 2},
		Models: []ModelPrice{
			{Model: "sonnet", Multiplier: 1, Visible: true},
			{Model: "opus", Aliases: []string{" opus-thinking "}, Multiplier: 2, Weights: &PerKind{Input: 1, Output: 5, CacheRead: 0.05, CacheWrite5m: 1.25, CacheWrite1h: 2}, Visible: true},
			{Model: "hidden", Multiplier: 3, Visible: false},
		},
	}
	b.Prepare()
	return b
}

func TestUsageFromTotalsSplitsCacheOutOfPrompt(t *testing.T) {
	cases := []struct {
		name                 string
		prompt, out          int64
		read, write, write1h *int64
		want                 Usage
	}{
		{"no cache reported", 1000, 10, nil, nil, nil, Usage{Input: 1000, Output: 10}},
		{"claude code turn", 173705, 138, i64(171281), i64(2422), i64(2422), Usage{Input: 2, Output: 138, CacheRead: 171281, CacheWrite1h: 2422}},
		{"tier unknown bills 5m", 100, 0, i64(10), i64(50), nil, Usage{Input: 40, CacheRead: 10, CacheWrite5m: 50}},
		{"split tiers", 100, 0, nil, i64(50), i64(20), Usage{Input: 50, CacheWrite5m: 30, CacheWrite1h: 20}},
		{"1h subset larger than total is trusted", 100, 0, nil, i64(10), i64(30), Usage{Input: 70, CacheWrite1h: 30}},
		{"lying upstream never goes negative", 100, -5, i64(500), nil, nil, Usage{Input: 0, CacheRead: 500}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := UsageFromTotals(c.prompt, c.out, c.read, c.write, c.write1h)
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestQuoteAppliesMultiplierAndPerKindWeights(t *testing.T) {
	b := testBook()
	u := Usage{Input: 1000, Output: 100, CacheRead: 10000, CacheWrite5m: 400, CacheWrite1h: 100}
	// sonnet defaults: 1000 + 500 + 1000 + 500 + 200 = 3200
	c, err := b.Quote("sonnet", u)
	if err != nil || c.Credits != 3200 || c.Model != "sonnet" || c.Version != 7 {
		t.Fatalf("sonnet: %+v %v", c, err)
	}
	// opus override: 2 × (1000 + 500 + 500 + 500 + 200) = 5400, reached via alias
	c, err = b.Quote("opus-thinking", u)
	if err != nil || c.Credits != 5400 || c.Model != "opus" {
		t.Fatalf("opus alias: %+v %v", c, err)
	}
}

func TestQuoteRoundsUpPerRequestButNotExactIntegers(t *testing.T) {
	b := testBook()
	c, _ := b.Quote("sonnet", Usage{CacheRead: 1})
	if c.Credits != 1 {
		t.Fatalf("fraction must round up to 1, got %d", c.Credits)
	}
	c, _ = b.Quote("sonnet", Usage{CacheRead: 30})
	if c.Credits != 3 {
		t.Fatalf("0.1×30 must stay 3 despite float noise, got %d (raw %v)", c.Credits, c.Raw)
	}
	c, _ = b.Quote("sonnet", Usage{})
	if c.Credits != 0 {
		t.Fatalf("empty usage must be free, got %d", c.Credits)
	}
}

func TestQuoteUnknownModel(t *testing.T) {
	b := testBook()
	if _, err := b.Quote("gpt-x", Usage{Input: 1}); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("want ErrNoPrice, got %v", err)
	}
	if _, err := b.Quote("  ", Usage{Input: 1}); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("blank model: want ErrNoPrice, got %v", err)
	}
	var nilBook *Book
	if _, ok := nilBook.Lookup("sonnet"); ok {
		t.Fatal("nil book must not resolve")
	}
}

func TestEstimateUsesDearestPromptWeight(t *testing.T) {
	b := testBook()
	// opus: 2 × (1000×2 (1h write) + 100×5) = 5000
	c, err := b.Estimate("opus", 1000, 100)
	if err != nil || c.Credits != 5000 {
		t.Fatalf("estimate: %+v %v", c, err)
	}
	actual, _ := b.Quote("opus", Usage{CacheWrite1h: 1000, Output: 100})
	if actual.Credits > c.Credits {
		t.Fatalf("estimate %d must cover the worst actual %d", c.Credits, actual.Credits)
	}
}

func TestValidateReportsEveryField(t *testing.T) {
	b := Book{
		Currency:  "dong",
		UnitName:  "",
		UnitPrice: -1,
		Defaults:  PerKind{},
		Models: []ModelPrice{
			{Model: "a", Multiplier: 0},
			{Model: "b", Aliases: []string{"a"}, Multiplier: 1, Weights: &PerKind{Input: -1, Output: 1}},
			{Model: " ", Multiplier: 1},
		},
		Packages: []Package{{Name: "", Credits: 0, Price: -2}},
	}
	err := b.Validate()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	want := []string{"currency", "unitName", "unitPrice", "defaults", "models[0].multiplier", "models[1].aliases[0]", "models[1].weights.input", "models[2].model", "packages[0].name", "packages[0].credits", "packages[0].price"}
	got := map[string]bool{}
	for _, f := range ve.Fields {
		got[f.Field] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing field error %q in %v", w, ve.Fields)
		}
	}
	// Every error carries a code so the admin UI can translate it.
	byField := map[string]FieldError{}
	for _, f := range ve.Fields {
		if f.Code == "" {
			t.Errorf("field error %q has no code", f.Field)
		}
		byField[f.Field] = f
	}
	if m := byField["models[0].multiplier"]; m.Code != CodeMultiplier || len(m.Args) != 1 || m.Args[0] != MaxMultiplier {
		t.Errorf("multiplier error = %+v, want code %q with max arg", m, CodeMultiplier)
	}
	if a := byField["models[1].aliases[0]"]; a.Code != CodeDuplicate || len(a.Args) != 2 || a.Args[0] != "a" {
		t.Errorf("duplicate alias error = %+v, want code %q naming \"a\"", a, CodeDuplicate)
	}
	d := Default()
	if err := d.Validate(); err != nil {
		t.Fatalf("default book must be valid: %v", err)
	}
}

func TestPublicHidesInvisibleAndPricesPerMillion(t *testing.T) {
	b := testBook()
	b.TypicalTurn = TurnProfile{CacheRead: 100000, Output: 1000}
	b.Packages = []Package{{Name: "Pro", Credits: 50_000_000, Price: 198_000}, {Name: "Dear", Credits: 1_000_000, Price: 9_999}}
	b.Prepare()
	pub := b.Public(false)
	if len(pub.Models) != 2 {
		t.Fatalf("hidden row leaked: %+v", pub.Models)
	}
	opus := pub.Models[1]
	if opus.CreditsPerMillion.Input != 2e6 || opus.PricePerMillion.Input != 8800 || math.Abs(opus.PricePerMillion.CacheRead-440) > 1e-6 {
		t.Fatalf("opus rates: %+v", opus)
	}
	// turn: 2 × (100000×0.05 + 1000×5) = 20000 credits = 88 VND
	if opus.TurnCredits != 20000 || math.Abs(opus.TurnPrice-88) > 1e-9 {
		t.Fatalf("opus turn: %d %v", opus.TurnCredits, opus.TurnPrice)
	}
	if pub.Currency != "VND" {
		t.Fatalf("currency not normalized: %q", pub.Currency)
	}
	if d := pub.Packages[0].Discount; math.Abs(d-0.1) > 1e-9 {
		t.Fatalf("discount = %v, want 0.1", d)
	}
	if pub.Packages[1].Discount != 0 {
		t.Fatalf("a bundle dearer than list has no discount")
	}
	if len(b.Public(true).Models) != 3 {
		t.Fatal("admin preview must include hidden rows")
	}
}

func TestCatalogIsolatesCallerMutationsAndIsRaceFree(t *testing.T) {
	src := testBook()
	c := NewCatalog(src)
	src.Models[0].Multiplier = 99
	src.Models[1].Weights.CacheRead = 99
	if m, _ := c.Book().Lookup("sonnet"); m.Multiplier != 1 {
		t.Fatalf("catalog shares the caller's slice")
	}
	if m, _ := c.Book().Lookup("opus"); m.Weights.CacheRead != 0.05 {
		t.Fatalf("catalog shares the caller's weights")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); c.Set(testBook()) }()
		go func() { defer wg.Done(); _, _ = c.Book().Quote("opus", Usage{Input: 10}) }()
	}
	wg.Wait()
	var nilCat *Catalog
	if nilCat.Book() != nil {
		t.Fatal("nil catalog must return nil book")
	}
}

func TestBookJSONRoundTripKeepsWeightsOptional(t *testing.T) {
	b := Default()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "index") {
		t.Fatal("index must not serialize")
	}
	var back Book
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	back.Prepare()
	if m, ok := back.Lookup("claude-opus-5-thinking"); !ok || m.Model != "claude-opus-5-5" {
		t.Fatalf("alias lost in round trip: %+v", m)
	}
	if m, _ := back.Lookup("claude-opus-5"); m.Weights != nil {
		t.Fatal("nil weights must stay nil (use defaults)")
	}
}

// A client-controlled output budget large enough to overflow int64 must make
// the estimate the largest charge, never a negative one that reserves nothing.
func TestEstimateSaturatesInsteadOfOverflowing(t *testing.T) {
	b := testBook()
	for _, maxOut := range []int64{9_000_000_000_000_000_000, math.MaxInt64} {
		for _, model := range []string{"sonnet", "opus"} {
			c, err := b.Estimate(model, 10, maxOut)
			if err != nil {
				t.Fatal(err)
			}
			if c.Credits != math.MaxInt64 {
				t.Fatalf("%s max output %d: credits %d, want saturation", model, maxOut, c.Credits)
			}
		}
	}
	if got := ceilCredits(math.Inf(1)); got != math.MaxInt64 {
		t.Fatalf("+Inf: %d", got)
	}
	if got := ceilCredits(math.NaN()); got != 0 {
		t.Fatalf("NaN: %d", got)
	}
	if got := ceilCredits(9.2e18); got != 9_200_000_000_000_000_000 {
		t.Fatalf("largest exact value: %d", got)
	}
}

// Every figure an administrator types is bounded, so the read model built from
// a saved book is always finite and encodable.
func TestValidateBoundsMagnitudesAndAliasLength(t *testing.T) {
	b := testBook()
	b.UnitPrice = 1.7e308
	b.Models[1].Aliases = []string{strings.Repeat("a", MaxAliasLen+1)}
	b.Packages = []Package{
		{Name: "Huge", Credits: MaxPackageCredits + 1, Price: 1},
		{Name: "Dear", Credits: 1, Price: math.Inf(1)},
		{Name: "Odd", Credits: 1, Price: math.NaN()},
	}
	var ve *ValidationError
	if err := b.Validate(); !errors.As(err, &ve) {
		t.Fatalf("want a validation error, got %v", err)
	}
	want := map[string]string{
		"unitPrice":            CodeMaxValue,
		"models[1].aliases[0]": CodeTooLong,
		"packages[0].credits":  CodeMaxValue,
		"packages[1].price":    CodeMaxValue,
		"packages[2].price":    CodeNonNegative,
	}
	got := map[string]FieldError{}
	for _, f := range ve.Fields {
		got[f.Field] = f
	}
	for field, code := range want {
		if got[field].Code != code {
			t.Fatalf("%s: code %q, want %q (fields %+v)", field, got[field].Code, code, ve.Fields)
		}
	}
	if args := got["unitPrice"].Args; len(args) != 1 || args[0] != int64(MaxPrice) {
		t.Fatalf("max_value must carry the maximum: %v", args)
	}
	if args := got["models[1].aliases[0]"].Args; len(args) != 1 || args[0] != MaxAliasLen {
		t.Fatalf("too_long must carry the maximum: %v", args)
	}

	ok := testBook()
	ok.UnitPrice = MaxPrice
	ok.Models[1].Aliases = []string{strings.Repeat("a", MaxAliasLen)}
	ok.Packages = []Package{{Name: "Max", Credits: MaxPackageCredits, Price: MaxPrice}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("values at the limits must pass: %v", err)
	}
	if _, err := json.Marshal(ok.Public(true)); err != nil {
		t.Fatalf("a book at the limits must encode: %v", err)
	}
}

// Two saves that finish out of order leave the newer version active.
func TestCatalogNeverReplacesANewerVersion(t *testing.T) {
	newer, older := testBook(), testBook()
	newer.Version, older.Version = 9, 8
	c := NewCatalog(newer)
	if c.Set(older) {
		t.Fatal("an older version replaced the active one")
	}
	if c.Book().Version != 9 {
		t.Fatalf("active version %d, want 9", c.Book().Version)
	}
	same := testBook()
	same.Version = 9
	same.Models[0].Multiplier = 3
	if !c.Set(same) || c.Book().Models[0].Multiplier != 3 {
		t.Fatal("the same version must still be replaceable")
	}

	c = NewCatalog(Book{})
	var wg sync.WaitGroup
	for v := int64(1); v <= 50; v++ {
		wg.Add(1)
		go func(v int64) {
			defer wg.Done()
			b := testBook()
			b.Version = v
			c.Set(b)
		}(v)
	}
	wg.Wait()
	if c.Book().Version != 50 {
		t.Fatalf("after concurrent saves the active version is %d, want 50", c.Book().Version)
	}
}

// The buyer view leaves out routing aliases; the admin preview keeps them.
func TestPublicDropsAliasesFromBuyerView(t *testing.T) {
	b := testBook()
	for _, m := range b.Public(false).Models {
		if len(m.Aliases) != 0 {
			t.Fatalf("buyer view shows aliases of %s: %v", m.Model, m.Aliases)
		}
	}
	raw, _ := json.Marshal(b.Public(false))
	if strings.Contains(string(raw), "aliases") || strings.Contains(string(raw), "opus-thinking") {
		t.Fatalf("aliases in the public JSON: %s", raw)
	}
	var found bool
	for _, m := range b.Public(true).Models {
		if m.Model == "opus" && len(m.Aliases) == 1 && m.Aliases[0] == "opus-thinking" {
			found = true
		}
	}
	if !found {
		t.Fatal("admin preview lost the aliases")
	}
}

func TestExplainAgreesWithQuoteAndListsUsedKinds(t *testing.T) {
	b := testBook()
	cases := []struct {
		model string
		u     Usage
	}{
		{"sonnet", Usage{Input: 1000, Output: 100, CacheRead: 10000, CacheWrite5m: 400, CacheWrite1h: 100}},
		{"opus-thinking", Usage{Output: 125, CacheRead: 626300, CacheWrite1h: 2300}},
		{"opus", Usage{Input: 3, Output: 7, CacheRead: 11}},
		{"hidden", Usage{}},
	}
	for _, c := range cases {
		q, qerr := b.Quote(c.model, c.u)
		ex, eerr := b.Explain(c.model, c.u)
		if qerr != nil || eerr != nil {
			t.Fatalf("%s: quote %v explain %v", c.model, qerr, eerr)
		}
		if ex.Credits != q.Credits || ex.Raw != q.Raw || ex.Model != q.Model || ex.Version != q.Version {
			t.Fatalf("%s: explain %+v disagrees with quote %+v", c.model, ex, q)
		}
		sum := 0.0
		for _, l := range ex.Lines {
			if l.Tokens <= 0 || l.Units != float64(l.Tokens)*l.Weight {
				t.Fatalf("%s: bad line %+v", c.model, l)
			}
			sum += l.Units
		}
		if math.Abs(sum*ex.Multiplier-ex.Raw) > 1e-6 {
			t.Fatalf("%s: lines sum %v × %v != raw %v", c.model, sum, ex.Multiplier, ex.Raw)
		}
	}

	ex, _ := b.Explain("opus-thinking", Usage{Output: 125, CacheRead: 626300, CacheWrite1h: 2300})
	want := []Line{
		{Kind: KindCacheRead, Tokens: 626300, Weight: 0.05, Units: 31315},
		{Kind: KindCacheWrite1h, Tokens: 2300, Weight: 2, Units: 4600},
		{Kind: KindOutput, Tokens: 125, Weight: 5, Units: 625},
	}
	if ex.Model != "opus" || ex.Multiplier != 2 || ex.Credits != 73080 || len(ex.Lines) != len(want) {
		t.Fatalf("alias explanation %+v", ex)
	}
	for i := range want {
		if ex.Lines[i] != want[i] {
			t.Fatalf("line %d = %+v, want %+v", i, ex.Lines[i], want[i])
		}
	}
	if empty, _ := b.Explain("hidden", Usage{}); empty.Lines == nil || len(empty.Lines) != 0 || empty.Credits != 0 {
		t.Fatalf("zero usage should explain as no lines and 0 credits: %+v", empty)
	}
	if _, err := b.Explain("nope", Usage{Input: 1}); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("unknown model: %v", err)
	}
}
