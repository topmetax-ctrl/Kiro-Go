package apikey

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"kiro-go/billing"
)

// MaxPriceBookNote bounds the change note stored with a price book version.
const MaxPriceBookNote = 240

// MaxPriceBookAuthor bounds the author stored with a version. The server
// writes it (never the administrator), so a longer one is cut, not refused.
const MaxPriceBookAuthor = 64

// PriceBookMeta describes one saved price book version for the history list.
type PriceBookMeta struct {
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	Author    string    `json:"author"`
	Note      string    `json:"note"`
	Published bool      `json:"published"`
	Models    int       `json:"models"`
}

// SavePriceBook validates b and stores it as a new, immutable version. The
// store assigns Version (from the table's AUTOINCREMENT, so numbers are never
// reused) and UpdatedAt (now); whatever b carried in those fields is ignored.
// The newest version is the active one. Validation failures are returned as
// *billing.ValidationError and nothing is stored.
func (s *Service) SavePriceBook(b billing.Book, author, note string) (billing.Book, error) {
	if s == nil {
		return billing.Book{}, ErrUnavailable
	}
	book := b.Clone()
	book.Prepare()
	if err := book.Validate(); err != nil {
		return billing.Book{}, err
	}
	author = truncateUTF8(strings.TrimSpace(author), MaxPriceBookAuthor)
	note = strings.TrimSpace(note)
	if len(note) > MaxPriceBookNote {
		return billing.Book{}, &billing.ValidationError{Fields: []billing.FieldError{{
			Field: "note", Code: billing.CodeTooLong, Args: []interface{}{MaxPriceBookNote},
			Message: fmt.Sprintf("at most %d characters", MaxPriceBookNote),
		}}}
	}
	now := s.now().UTC().Truncate(time.Second)

	tx, err := s.db.Begin()
	if err != nil {
		return billing.Book{}, err
	}
	defer tx.Rollback()
	// The version number only exists once the row does, and the stored body
	// carries it too, so the row is inserted and its body written inside one
	// transaction. Outside it the version is never seen without its body.
	res, err := tx.Exec(`INSERT INTO price_books(created_at, author, note, body) VALUES(?,?,?,'{}')`,
		now.Unix(), author, note)
	if err != nil {
		return billing.Book{}, fmt.Errorf("insert price book: %w", err)
	}
	version, err := res.LastInsertId()
	if err != nil {
		return billing.Book{}, fmt.Errorf("price book version: %w", err)
	}
	book.Version = version
	book.UpdatedAt = now
	body, err := json.Marshal(book)
	if err != nil {
		return billing.Book{}, fmt.Errorf("encode price book: %w", err)
	}
	if _, err := tx.Exec(`UPDATE price_books SET body=? WHERE version=?`, string(body), version); err != nil {
		return billing.Book{}, fmt.Errorf("store price book: %w", err)
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return billing.Book{}, err
	}
	return book, nil
}

// ActivePriceBook returns the newest saved version. ok is false when no book
// has been saved yet.
func (s *Service) ActivePriceBook() (book billing.Book, ok bool, err error) {
	if s == nil {
		return billing.Book{}, false, ErrUnavailable
	}
	var version, created int64
	var body string
	err = s.db.QueryRow(`SELECT version, created_at, body FROM price_books ORDER BY version DESC LIMIT 1`).
		Scan(&version, &created, &body)
	if err == sql.ErrNoRows {
		return billing.Book{}, false, nil
	}
	if err != nil {
		return billing.Book{}, false, err
	}
	book, err = decodePriceBook(version, created, body)
	if err != nil {
		return billing.Book{}, false, err
	}
	return book, true, nil
}

// NewestDecodablePriceBook returns the newest saved version whose body
// decodes, skipping any that do not. It is the fallback when the active book
// cannot be loaded. ok is false when no saved version decodes.
func (s *Service) NewestDecodablePriceBook() (book billing.Book, ok bool, err error) {
	if s == nil {
		return billing.Book{}, false, ErrUnavailable
	}
	rows, err := s.db.Query(`SELECT version, created_at, body FROM price_books ORDER BY version DESC`)
	if err != nil {
		return billing.Book{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var version, created int64
		var body string
		if err := rows.Scan(&version, &created, &body); err != nil {
			return billing.Book{}, false, err
		}
		if b, err := decodePriceBook(version, created, body); err == nil {
			return b, true, nil
		}
	}
	return billing.Book{}, false, rows.Err()
}

// PriceBookVersion returns one saved version, or ErrNotFound.
func (s *Service) PriceBookVersion(v int64) (billing.Book, error) {
	book, _, err := s.PriceBookWithMeta(v)
	return book, err
}

// PriceBookWithMeta returns one saved version together with the history entry
// that describes it, or ErrNotFound.
func (s *Service) PriceBookWithMeta(v int64) (billing.Book, PriceBookMeta, error) {
	if s == nil {
		return billing.Book{}, PriceBookMeta{}, ErrUnavailable
	}
	var created int64
	var author, note, body string
	err := s.db.QueryRow(`SELECT created_at, author, note, body FROM price_books WHERE version=?`, v).
		Scan(&created, &author, &note, &body)
	if err == sql.ErrNoRows {
		return billing.Book{}, PriceBookMeta{}, ErrNotFound
	}
	if err != nil {
		return billing.Book{}, PriceBookMeta{}, err
	}
	book, err := decodePriceBook(v, created, body)
	if err != nil {
		return billing.Book{}, PriceBookMeta{}, err
	}
	meta := PriceBookMeta{
		Version:   v,
		CreatedAt: book.UpdatedAt,
		Author:    author,
		Note:      note,
		Published: book.Published,
		Models:    len(book.Models),
	}
	return book, meta, nil
}

// PriceBookVersionBefore returns the newest saved version below v. ok is false
// when no version is older than v, as for the first one. The answer comes
// from the table, so it stays right if the numbering ever has a gap.
func (s *Service) PriceBookVersionBefore(v int64) (version int64, ok bool, err error) {
	if s == nil {
		return 0, false, ErrUnavailable
	}
	err = s.db.QueryRow(`SELECT version FROM price_books WHERE version < ? ORDER BY version DESC LIMIT 1`, v).Scan(&version)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return version, true, nil
}

// PriceBookVersions lists saved versions, newest first. limit <= 0 means 50;
// it is capped at 500.
func (s *Service) PriceBookVersions(limit int) ([]PriceBookMeta, error) {
	if s == nil {
		return nil, ErrUnavailable
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT version, created_at, author, note, body FROM price_books ORDER BY version DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PriceBookMeta, 0, limit)
	for rows.Next() {
		var m PriceBookMeta
		var created int64
		var body string
		if err := rows.Scan(&m.Version, &created, &m.Author, &m.Note, &body); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(created, 0).UTC()
		var head struct {
			Published bool              `json:"published"`
			Models    []json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal([]byte(body), &head); err != nil {
			return nil, fmt.Errorf("price book %d: %w", m.Version, err)
		}
		m.Published = head.Published
		m.Models = len(head.Models)
		out = append(out, m)
	}
	return out, rows.Err()
}

// decodePriceBook parses a stored body. The row's version and creation time
// are authoritative over whatever the body says.
func decodePriceBook(version, created int64, body string) (billing.Book, error) {
	var b billing.Book
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return billing.Book{}, fmt.Errorf("price book %d: %w", version, err)
	}
	b.Version = version
	b.UpdatedAt = time.Unix(created, 0).UTC()
	b.Prepare()
	return b, nil
}

// truncateUTF8 cuts s to at most max bytes without splitting a character.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
