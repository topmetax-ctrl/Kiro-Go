package billing

import "time"

// PublicModel is a price row with everything a buyer-facing page needs
// already computed, so no client re-implements the charging formula.
type PublicModel struct {
	Model       string   `json:"model"`
	Aliases     []string `json:"aliases,omitempty"`
	DisplayName string   `json:"displayName"`
	Family      string   `json:"family,omitempty"`
	Badge       string   `json:"badge,omitempty"`
	Description string   `json:"description,omitempty"`
	Multiplier  float64  `json:"multiplier"`
	Visible     bool     `json:"visible"`
	// CreditsPerMillion is credits charged per million tokens of each kind.
	CreditsPerMillion PerKind `json:"creditsPerMillion"`
	// PricePerMillion is the list price in Currency per million tokens of each kind.
	PricePerMillion PerKind `json:"pricePerMillion"`
	// TurnCredits and TurnPrice price the book's typical request on this model.
	TurnCredits int64   `json:"turnCredits"`
	TurnPrice   float64 `json:"turnPrice"`
}

// PublicPackage is a bundle with its effective unit price and discount.
type PublicPackage struct {
	Name      string  `json:"name"`
	Credits   int64   `json:"credits"`
	Price     float64 `json:"price"`
	Highlight bool    `json:"highlight,omitempty"`
	Note      string  `json:"note,omitempty"`
	// UnitPrice is Price per million credits; Discount is the saving against
	// the book's list UnitPrice as a fraction (0.1 = 10% off). Zero when the
	// list price is zero or the bundle is dearer than list.
	UnitPrice float64 `json:"unitPrice"`
	Discount  float64 `json:"discount"`
}

// PublicBook is the read model served to the pricing page and the admin preview.
type PublicBook struct {
	Version     int64           `json:"version"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	Published   bool            `json:"published"`
	Currency    string          `json:"currency"`
	UnitName    string          `json:"unitName"`
	UnitPrice   float64         `json:"unitPrice"`
	Defaults    PerKind         `json:"defaults"`
	TypicalTurn TurnProfile     `json:"typicalTurn"`
	Models      []PublicModel   `json:"models"`
	Packages    []PublicPackage `json:"packages"`
}

// Public builds the read model. includeHidden=false drops rows with
// Visible=false (the buyer view); the admin preview passes true.
func (b *Book) Public(includeHidden bool) PublicBook {
	out := PublicBook{
		Version:     b.Version,
		UpdatedAt:   b.UpdatedAt,
		Published:   b.Published,
		Currency:    b.Currency,
		UnitName:    b.UnitName,
		UnitPrice:   b.UnitPrice,
		Defaults:    b.Defaults,
		TypicalTurn: b.TypicalTurn,
		Models:      make([]PublicModel, 0, len(b.Models)),
		Packages:    make([]PublicPackage, 0, len(b.Packages)),
	}
	turn := Usage(b.TypicalTurn)
	for _, m := range b.Models {
		if !m.Visible && !includeHidden {
			continue
		}
		credits := b.WeightsFor(m).scale(m.Multiplier * 1e6)
		pm := PublicModel{
			Model:             m.Model,
			DisplayName:       m.Name(),
			Family:            m.Family,
			Badge:             m.Badge,
			Description:       m.Description,
			Multiplier:        m.Multiplier,
			Visible:           m.Visible,
			CreditsPerMillion: credits,
			PricePerMillion:   credits.scale(b.UnitPrice / 1e6),
		}
		if includeHidden {
			// Aliases are routing names; only the admin preview shows them.
			pm.Aliases = append([]string(nil), m.Aliases...)
		}
		if c, err := b.Quote(m.Model, turn); err == nil {
			pm.TurnCredits = c.Credits
			pm.TurnPrice = float64(c.Credits) * b.UnitPrice / 1e6
		}
		out.Models = append(out.Models, pm)
	}
	for _, p := range b.Packages {
		pp := PublicPackage{Name: p.Name, Credits: p.Credits, Price: p.Price, Highlight: p.Highlight, Note: p.Note}
		if p.Credits > 0 {
			pp.UnitPrice = p.Price / float64(p.Credits) * 1e6
			if b.UnitPrice > 0 && pp.UnitPrice < b.UnitPrice {
				pp.Discount = 1 - pp.UnitPrice/b.UnitPrice
			}
		}
		out.Packages = append(out.Packages, pp)
	}
	return out
}
