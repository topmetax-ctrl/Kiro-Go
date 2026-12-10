package proxy

import (
	"errors"
	"sync"
	"time"

	"kiro-go/apikey"
	"kiro-go/billing"
	"kiro-go/logger"
)

// portalEvent is one request history row as the buyer portal sends it: the
// stored event plus, when it can be shown exactly, how its credits were
// charged.
type portalEvent struct {
	apikey.PublicEvent
	Credit *portalCredit `json:"credit,omitempty"`
}

// portalCredit explains one charge with the price book version that made it.
// UnitPrice (the list price of one million credits) and Currency are set only
// when that version was published, the same rule as the summary's creditPrice.
//
// Waived is set on a refusal whose charge the billing policy waived: the
// explanation then prices the usage as it would have been charged, and the
// request's credits are 0.
type portalCredit struct {
	billing.Explanation
	UnitPrice float64 `json:"unitPrice,omitempty"`
	Currency  string  `json:"currency,omitempty"`
	Waived    bool    `json:"waived,omitempty"`
}

// portalBookCacheCap bounds how many old price book versions the portal keeps
// in memory (a book is a few KB). Saved versions never change, so entries
// never go stale; at the cap one entry makes room for the next.
const portalBookCacheCap = 256

// portalBookRetry is how long a version that failed to load stays hidden
// before the next read is tried.
const portalBookRetry = time.Minute

// portalBookCache holds price book versions the portal has explained charges
// with, so a history page costs at most one read per version per process
// instead of one per row.
type portalBookCache struct {
	mu    sync.Mutex
	books map[int64]portalBookEntry
}

// portalBookEntry is a loaded version, or a nil book for one that could not
// be loaded: forever when it is not stored, until retryAt after any other
// error (a busy or damaged database must not hide breakdowns for good).
type portalBookEntry struct {
	book    *billing.Book
	retryAt time.Time
}

// portalEventView shapes a stored event for the portal: identity stripped and
// the credit breakdown attached when it adds up. It runs on the history read
// paths only, never on the request path.
func (h *Handler) portalEventView(ev apikey.PublicEvent) portalEvent {
	return portalEvent{PublicEvent: ev.PortalView(), Credit: explainCredits(h.priceBookAt(ev.PriceVersion), ev)}
}

// explainCredits re-prices ev with the book version that charged it and
// returns the steps, or nil when they cannot be shown exactly: the request
// was not priced, its version cannot be read, or re-pricing does not give the
// stored credits. A breakdown that does not add up to the charge is never sent.
// A waived refusal (stored credits 0) is explained with the charge it was
// spared and marked Waived.
func explainCredits(book *billing.Book, ev apikey.PublicEvent) *portalCredit {
	if book == nil || ev.PriceVersion <= 0 || book.Version != ev.PriceVersion {
		return nil
	}
	usage := billing.UsageFromTotals(ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.CacheWriteTokens, ev.CacheWrite1hTokens)
	ex, err := book.Explain(ev.ClientModel, usage)
	if err != nil {
		return nil
	}
	waived := ev.CreditsWaived && ev.Credits == 0 && ex.Credits > 0
	if !waived && float64(ex.Credits) != ev.Credits {
		return nil
	}
	pc := &portalCredit{Explanation: ex, Waived: waived}
	if book.Published && book.UnitPrice > 0 {
		pc.UnitPrice, pc.Currency = book.UnitPrice, book.Currency
	}
	return pc
}

// priceBookAt returns the saved price book with the given version, or nil.
// The active book answers without a read; older versions are read once and
// kept.
func (h *Handler) priceBookAt(version int64) *billing.Book {
	if version <= 0 {
		return nil
	}
	if b := h.priceBook(); b != nil && b.Version == version {
		return b
	}
	if h == nil || h.keys == nil {
		return nil
	}
	c := &h.portalBooks
	now := time.Now()
	c.mu.Lock()
	e, ok := c.books[version]
	c.mu.Unlock()
	if ok && (e.retryAt.IsZero() || now.Before(e.retryAt)) {
		return e.book
	}
	book, err := h.keys.PriceBookVersion(version)
	switch {
	case err == nil:
		e = portalBookEntry{book: &book}
	case errors.Is(err, apikey.ErrNotFound):
		e = portalBookEntry{}
	default:
		logger.Warnf("[Portal] price book version %d unreadable; its credit breakdowns are hidden for %s: %v", version, portalBookRetry, err)
		e = portalBookEntry{retryAt: now.Add(portalBookRetry)}
	}
	c.mu.Lock()
	if c.books == nil {
		c.books = make(map[int64]portalBookEntry)
	}
	if _, had := c.books[version]; !had && len(c.books) >= portalBookCacheCap {
		for v := range c.books {
			delete(c.books, v)
			break
		}
	}
	c.books[version] = e
	c.mu.Unlock()
	return e.book
}
