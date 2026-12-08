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

// Set publishes a deep copy of b as the active book.
func (c *Catalog) Set(b Book) {
	if c == nil {
		return
	}
	nb := b.Clone()
	nb.Prepare()
	c.cur.Store(&nb)
}
