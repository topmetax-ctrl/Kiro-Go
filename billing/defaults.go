package billing

// Default is the first book a fresh store is seeded with. It is unpublished:
// an administrator reviews and publishes it from the admin pricing page.
//
// Multipliers follow the ratio of Anthropic list input prices with Sonnet as
// 1.0, and weights follow Anthropic's per-kind ratios (output 5×, 5-minute
// cache write 1.25×, 1-hour write 2×, cache read 10%, or less on the 5.5
// generation). The typical turn is a measured Claude Code request: a 370k
// prompt that is almost entirely a cache read.
func Default() Book {
	std := PerKind{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite5m: 1.25, CacheWrite1h: 2}
	gen55 := PerKind{Input: 1, Output: 5, CacheRead: 0.05, CacheWrite5m: 1.25, CacheWrite1h: 2}
	haiku55 := std
	fable52 := PerKind{Input: 1, Output: 5, CacheRead: 0.025, CacheWrite5m: 1.25, CacheWrite1h: 2}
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
			{Model: "claude-haiku-5-5", Aliases: []string{"claude-haiku-4-5"}, DisplayName: "Claude Haiku 5.5", Family: "Haiku", Multiplier: 0.05, Weights: w(haiku55), Visible: true, Description: "Nhanh và rẻ nhất, hợp cho việc nhẹ và tác vụ nền."},
			{Model: "claude-sonnet-5-5", Aliases: []string{"claude-sonnet-5"}, DisplayName: "Claude Sonnet 5.5", Family: "Sonnet", Multiplier: 1, Weights: w(gen55), Visible: true, Badge: "Phổ biến", Description: "Cân bằng giữa chất lượng và chi phí, dùng hằng ngày."},
			{Model: "claude-opus-5-5", Aliases: []string{"claude-opus-5-thinking"}, DisplayName: "Claude Opus 5.5", Family: "Opus", Multiplier: 2, Weights: w(gen55), Visible: true, Description: "Thông minh hơn cho việc khó, code lớn và suy luận dài."},
			{Model: "claude-opus-5", DisplayName: "Claude Opus 5", Family: "Opus", Multiplier: 2.5, Visible: false},
			{Model: "claude-fable-5-2", DisplayName: "Claude Fable 5.2", Family: "Fable", Multiplier: 4, Weights: w(fable52), Visible: true, Description: "Mạnh nhất, giá cao nhất. Chỉ dùng khi thật sự cần."},
			{Model: "claude-fable-5", DisplayName: "Claude Fable 5", Family: "Fable", Multiplier: 5, Visible: false},
		},
		Packages: []Package{
			{Name: "Starter", Credits: 10_000_000, Price: 44_000},
			{Name: "Pro", Credits: 50_000_000, Price: 210_000, Highlight: true},
			{Name: "Team", Credits: 200_000_000, Price: 800_000},
		},
	}
}
