package billing

// Default is the first book a fresh store is seeded with. It is unpublished:
// an administrator reviews and publishes it from the admin pricing page.
//
// Multipliers follow the ratio of Anthropic list input prices with Sonnet as
// 1.0, and weights follow Anthropic's per-kind ratios (output 5×, 5-minute
// cache write 1.25×, 1-hour write 2×, cache read 10%, or 5% for Sonnet and
// Opus 5.5). The typical turn is a measured Claude Code request: a 370k
// prompt that is almost entirely a cache read.
//
// Two rows depart from a plain reading of the list:
//
//   - Fable 5.2 uses the Opus 5.5 weights with twice its multiplier, so it
//     costs exactly 2× Opus 5.5 on every token kind and per request. The
//     list prices a Fable cache read the same as an Opus one, which makes
//     the typical turn only about 1.6× Opus. Real Fable requests write about
//     twice the output of Opus ones and so already cost about 2× at list,
//     and Anthropic does not publish how much faster Fable drains the
//     subscription capacity it is served from, so a flat 2× is the simple,
//     safe price.
//   - Haiku 5.5 is priced at its list rate for prompts above 100K tokens
//     (multiplier 0.25), not its short-prompt rate (0.05). Claude Code
//     prompts are mostly above 100K, so the short-prompt rate would
//     under-charge most Haiku requests five times over.
func Default() Book {
	std := PerKind{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite5m: 1.25, CacheWrite1h: 2}
	gen55 := PerKind{Input: 1, Output: 5, CacheRead: 0.05, CacheWrite5m: 1.25, CacheWrite1h: 2}
	haiku55 := std
	w := func(p PerKind) *PerKind { return &p }
	return Book{
		Published: false,
		Currency:  "VND",
		UnitName:  "credit",
		UnitPrice: 4400,
		Defaults:  std,
		TypicalTurn: TurnProfile{
			Input:        2000,
			Output:       900,
			CacheRead:    358000,
			CacheWrite1h: 12000,
		},
		Models: []ModelPrice{
			{Model: "claude-haiku-5-5", Aliases: []string{"claude-haiku-4-5"}, DisplayName: "Claude Haiku 5.5", Family: "Haiku", Multiplier: 0.25, Weights: w(haiku55), Visible: true, Description: "Nhanh và rẻ nhất, hợp cho việc nhẹ và tác vụ nền."},
			{Model: "claude-sonnet-5-5", Aliases: []string{"claude-sonnet-5"}, DisplayName: "Claude Sonnet 5.5", Family: "Sonnet", Multiplier: 1, Weights: w(gen55), Visible: true, Badge: "Phổ biến", Description: "Cân bằng giữa chất lượng và chi phí, dùng hằng ngày."},
			{Model: "claude-opus-5-5", Aliases: []string{"claude-opus-5-thinking"}, DisplayName: "Claude Opus 5.5", Family: "Opus", Multiplier: 2, Weights: w(gen55), Visible: true, Description: "Thông minh hơn cho việc khó, code lớn và suy luận dài."},
			{Model: "claude-opus-5", DisplayName: "Claude Opus 5", Family: "Opus", Multiplier: 2.5, Visible: false},
			{Model: "claude-fable-5-2", DisplayName: "Claude Fable 5.2", Family: "Fable", Multiplier: 4, Weights: w(gen55), Visible: true, Description: "Mạnh nhất, giá cao nhất. Chỉ dùng khi thật sự cần."},
			{Model: "claude-fable-5", DisplayName: "Claude Fable 5", Family: "Fable", Multiplier: 5, Visible: false},
		},
		Packages: []Package{
			{Name: "Starter", Credits: 10_000_000, Price: 44_000},
			{Name: "Pro", Credits: 50_000_000, Price: 210_000, Highlight: true},
			{Name: "Team", Credits: 200_000_000, Price: 800_000},
		},
	}
}
