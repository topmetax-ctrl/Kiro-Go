package apikey

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"kiro-go/billing"
)

// One version's book and history entry load together, and the entry is the
// same one the history list shows.
func TestPriceBookWithMetaMatchesTheHistoryList(t *testing.T) {
	s := testService(t)
	if _, err := s.SavePriceBook(billing.Default(), "system", "initial price book"); err != nil {
		t.Fatal(err)
	}
	edited := billing.Default()
	edited.Published = true
	edited.Models = edited.Models[:3]
	saved, err := s.SavePriceBook(edited, "admin (203.0.113.5)", "trim")
	if err != nil {
		t.Fatal(err)
	}
	book, meta, err := s.PriceBookWithMeta(saved.Version)
	if err != nil {
		t.Fatal(err)
	}
	if book.Version != saved.Version || len(book.Models) != 3 || !book.Published {
		t.Fatalf("book %+v", book)
	}
	if _, ok := book.Lookup("claude-opus-5-thinking"); !ok {
		t.Fatal("the loaded book must be indexed")
	}
	list, err := s.PriceBookVersions(10)
	if err != nil || len(list) != 2 {
		t.Fatalf("versions: %v %+v", err, list)
	}
	if !reflect.DeepEqual(meta, list[0]) {
		t.Fatalf("meta %+v, history entry %+v", meta, list[0])
	}
	if meta.Author != "admin (203.0.113.5)" || meta.Note != "trim" || meta.Models != 3 || !meta.Published {
		t.Fatalf("meta %+v", meta)
	}
	if _, _, err := s.PriceBookWithMeta(42); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	var nilSvc *Service
	if _, _, err := nilSvc.PriceBookWithMeta(1); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil service: %v", err)
	}
}

func TestPriceBookVersionBefore(t *testing.T) {
	s := testService(t)
	if _, ok, err := s.PriceBookVersionBefore(5); ok || err != nil {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.SavePriceBook(billing.Default(), "admin", ""); err != nil {
			t.Fatal(err)
		}
	}
	// A gap in the numbering is skipped, not reported as a missing version.
	if _, err := s.db.Exec(`DELETE FROM price_books WHERE version=2`); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		v    int64
		want int64
		ok   bool
	}{
		{1, 0, false},
		{2, 1, true},
		{3, 1, true},
		{100, 3, true},
	}
	for _, c := range cases {
		got, ok, err := s.PriceBookVersionBefore(c.v)
		if err != nil || ok != c.ok || got != c.want {
			t.Fatalf("before %d: got %d ok=%v err=%v, want %d ok=%v", c.v, got, ok, err, c.want, c.ok)
		}
	}
}

// Every field problem the store reports carries a code the admin UI can
// translate; a long note names its limit.
func TestPriceBookNoteErrorHasACode(t *testing.T) {
	s := testService(t)
	_, err := s.SavePriceBook(billing.Default(), "admin", strings.Repeat("n", MaxPriceBookNote+1))
	var ve *billing.ValidationError
	if !errors.As(err, &ve) || len(ve.Fields) != 1 {
		t.Fatalf("want one field error, got %v", err)
	}
	f := ve.Fields[0]
	if f.Field != "note" || f.Code != billing.CodeTooLong || len(f.Args) != 1 || f.Args[0] != MaxPriceBookNote {
		t.Fatalf("note error %+v", f)
	}
}

// The author is written by the server; whatever it is handed is stored
// trimmed and cut to MaxPriceBookAuthor bytes, never splitting a character.
func TestPriceBookAuthorIsBounded(t *testing.T) {
	s := testService(t)
	long := "admin (" + strings.Repeat("é", 60) + ")"
	if _, err := s.SavePriceBook(billing.Default(), long, ""); err != nil {
		t.Fatal(err)
	}
	vs, err := s.PriceBookVersions(1)
	if err != nil || len(vs) != 1 {
		t.Fatalf("versions: %v %+v", err, vs)
	}
	got := vs[0].Author
	if len(got) > MaxPriceBookAuthor || !utf8.ValidString(got) || !strings.HasPrefix(long, got) || len(got) < MaxPriceBookAuthor-1 {
		t.Fatalf("author %q (%d bytes)", got, len(got))
	}
}
