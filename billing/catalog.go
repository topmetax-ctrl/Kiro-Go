package billing

import "sync/atomic"

// Catalog holds the active book for lock-free reads on the request path.
// Writers replace the whole book; readers never see a partial update.
type Catalog struct {
	cur atomic.Pointer[Book]
}

// NewCatalog returns a catalog serving b.
func NewCatalog(b Book) *Catalog {
	c := &Catalog{}
	c.Set(b)
	return c
}

// Book returns the active book, or nil when none was set. Callers must treat
// it as read-only.
func (c *Catalog) Book() *Book {
	if c == nil {
		return nil
	}
	return c.cur.Load()
}

// Set publishes a deep copy of b as the active book, unless the active book
// has a higher Version: two saves that finish out of order must leave the
// newer one active, the same book a restart would load. It reports whether b
// became active.
func (c *Catalog) Set(b Book) bool {
	if c == nil {
		return false
	}
	nb := b.Clone()
	nb.Prepare()
	for {
		cur := c.cur.Load()
		if cur != nil && cur.Version > nb.Version {
			return false
		}
		if c.cur.CompareAndSwap(cur, &nb) {
			return true
		}
	}
}
