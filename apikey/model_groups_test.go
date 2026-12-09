package apikey

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func mustGroup(t *testing.T, s *Service, name string, models ...string) ModelGroup {
	t.Helper()
	g, err := s.CreateModelGroup(ModelGroupInput{Name: name, Models: models})
	if err != nil {
		t.Fatalf("create group %s: %v", name, err)
	}
	return g
}

func rawMetadata(t *testing.T, s *Service, id string) string {
	t.Helper()
	var raw string
	if err := s.db.QueryRow(`SELECT metadata FROM api_keys WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func join(list []string) string { return strings.Join(list, ",") }

func TestModelGroupCreateListValidate(t *testing.T) {
	s := testService(t)
	vip, err := s.CreateModelGroup(ModelGroupInput{Name: "  VIP ", Description: " paid ", Models: []string{"m2", " m1", "m2"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(vip.ID, "mg_") || vip.Name != "VIP" || vip.Description != "paid" || join(vip.Models) != "m1,m2" {
		t.Fatalf("created %+v", vip)
	}
	mustGroup(t, s, "Công khai", "m1")
	mustGroup(t, s, "basic", "m3")

	groups, err := s.ListModelGroups()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range groups {
		names = append(names, g.Name)
	}
	if join(names) != "basic,Công khai,VIP" {
		t.Fatalf("list order: %q", names)
	}

	for _, name := range []string{"vip", "CÔNG KHAI"} {
		if _, err := s.CreateModelGroup(ModelGroupInput{Name: name, Models: []string{"m1"}}); !errors.Is(err, ErrModelGroupNameTaken) {
			t.Fatalf("duplicate name %q: err=%v", name, err)
		}
	}
	bad := []ModelGroupInput{
		{Name: "", Models: []string{"m1"}},
		{Name: strings.Repeat("é", maxModelGroupNameRunes+1), Models: []string{"m1"}},
		{Name: "long-desc", Description: strings.Repeat("d", maxModelGroupDescription+1), Models: []string{"m1"}},
		{Name: "empty", Models: nil},
		{Name: "blank", Models: []string{" ", ""}},
		{Name: "huge-name", Models: []string{strings.Repeat("x", maxAllowedModelBytes+1)}},
	}
	for _, in := range bad {
		if _, err := s.CreateModelGroup(in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%q: err=%v", in.Name, err)
		}
	}
	if _, err := s.CreateModelGroup(ModelGroupInput{Name: strings.Repeat("é", maxModelGroupNameRunes), Models: []string{"m1"}}); err != nil {
		t.Fatalf("name at the rune limit: %v", err)
	}

	// Renaming to its own name in another case is not a conflict; taking
	// another group's name is.
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "vip", Models: []string{"m1"}}); err != nil {
		t.Fatalf("self rename: %v", err)
	}
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "Basic", Models: []string{"m1"}}); !errors.Is(err, ErrModelGroupNameTaken) {
		t.Fatalf("rename onto another group: %v", err)
	}
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "vip"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("update to zero models: %v", err)
	}
	if _, _, err := s.UpdateModelGroup("mg_missing", ModelGroupInput{Name: "x", Models: []string{"m1"}}); !errors.Is(err, ErrModelGroupNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if err := s.DeleteModelGroup("mg_missing"); !errors.Is(err, ErrModelGroupNotFound) {
		t.Fatalf("delete missing: %v", err)
	}
}

func TestModelGroupCountLimit(t *testing.T) {
	s := testService(t)
	for i := 0; i < maxModelGroups; i++ {
		mustGroup(t, s, fmt.Sprintf("g%03d", i), "m1")
	}
	if _, err := s.CreateModelGroup(ModelGroupInput{Name: "one-too-many", Models: []string{"m1"}}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("group %d: err=%v", maxModelGroups+1, err)
	}
}

func TestModelGroupKeyCreateMaterializesUnion(t *testing.T) {
	s := testService(t)
	a := mustGroup(t, s, "A", "m1", "m2")
	b := mustGroup(t, s, "B", "m2", "m3")
	rec, secret, err := s.Create(CreateInput{Name: "k", Enabled: true,
		ModelGroups: []string{b.ID, a.ID, a.ID}, ExtraModels: []string{"x", "m1"},
		AllowedModels: []string{"ignored"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{a.ID, b.ID}
	slices.Sort(want)
	if join(rec.Key.ModelGroups) != join(want) || join(rec.Key.ExtraModels) != "m1,x" || join(rec.Key.AllowedModels) != "m1,m2,m3,x" {
		t.Fatalf("record %+v", rec.Key)
	}
	got, err := s.Lookup(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !ModelAllowed(got.Key.AllowedModels, "m3") || ModelAllowed(got.Key.AllowedModels, "ignored") {
		t.Fatalf("lookup allowed: %q", got.Key.AllowedModels)
	}
	raw := rawMetadata(t, s, rec.Key.ID)
	if !strings.Contains(raw, `"allowedModels":["m1","m2","m3","x"]`) || !strings.Contains(raw, `"extraModels":["m1","x"]`) {
		t.Fatalf("metadata %s", raw)
	}

	// Groups without extras: no extraModels field.
	onlyGroup, _, err := s.Create(CreateInput{Name: "g", Enabled: true, ModelGroups: []string{a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if onlyGroup.Key.ExtraModels != nil || join(onlyGroup.Key.AllowedModels) != "m1,m2" {
		t.Fatalf("group-only key %+v", onlyGroup.Key)
	}

	// Present-but-empty new fields win over the older list: every model.
	open, _, err := s.Create(CreateInput{Name: "open", Enabled: true, ModelGroups: []string{}, AllowedModels: []string{"m9"}})
	if err != nil {
		t.Fatal(err)
	}
	if open.Key.AllowedModels != nil || rawMetadata(t, s, open.Key.ID) != "{}" {
		t.Fatalf("empty selection must be unrestricted: %+v", open.Key)
	}

	if _, _, err := s.Create(CreateInput{Name: "bad", Enabled: true, ModelGroups: []string{"mg_nope"}}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("unknown group: %v", err)
	}

	issued, err := s.CreateBatch(3, CreateInput{Name: "team", Enabled: true, ModelGroups: []string{b.ID}})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range issued {
		if join(it.Record.Key.AllowedModels) != "m2,m3" || join(it.Record.Key.ModelGroups) != b.ID {
			t.Fatalf("batch %s: %+v", it.Record.Key.Name, it.Record.Key)
		}
	}
	if _, err := s.CreateBatch(2, CreateInput{Name: "bad", Enabled: true, ModelGroups: []string{"mg_nope"}}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("batch unknown group: %v", err)
	}
	all, total, err := s.List(ListQuery{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if total != len(all) || total != 6 {
		t.Fatalf("a refused batch must store nothing: total=%d", total)
	}
}

// A key without groups is stored exactly as before groups existed, so an older
// binary reads and rewrites it unchanged.
func TestModelGroupLegacyRequestStoredAsBefore(t *testing.T) {
	s := testService(t)
	rec, _, err := s.Create(CreateInput{Name: "legacy", Enabled: true, AllowedModels: []string{"m2", "m1"}})
	if err != nil {
		t.Fatal(err)
	}
	if raw := rawMetadata(t, s, rec.Key.ID); raw != `{"allowedModels":["m1","m2"]}` {
		t.Fatalf("metadata %s", raw)
	}
	if rec.Key.ModelGroups != nil || join(rec.Key.ExtraModels) != "m1,m2" {
		t.Fatalf("legacy key %+v", rec.Key)
	}
}

func TestModelGroupKeyUpdatePatchSemantics(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "v1", "v2")
	pub := mustGroup(t, s, "Public", "p1")
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{vip.ID}, ExtraModels: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID

	// Only extras: groups kept.
	extras := []string{"y"}
	if rec, err = s.Update(id, UpdateInput{ExtraModels: &extras}); err != nil {
		t.Fatal(err)
	}
	if join(rec.Key.ModelGroups) != vip.ID || join(rec.Key.AllowedModels) != "v1,v2,y" {
		t.Fatalf("extras-only patch: %+v", rec.Key)
	}
	// Only groups: extras kept.
	groups := []string{pub.ID}
	if rec, err = s.Update(id, UpdateInput{ModelGroups: &groups}); err != nil {
		t.Fatal(err)
	}
	if join(rec.Key.ExtraModels) != "y" || join(rec.Key.AllowedModels) != "p1,y" {
		t.Fatalf("groups-only patch: %+v", rec.Key)
	}
	// Unrelated patch leaves the selection alone.
	name := "renamed"
	if rec, err = s.Update(id, UpdateInput{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if join(rec.Key.ModelGroups) != pub.ID || join(rec.Key.AllowedModels) != "p1,y" {
		t.Fatalf("unrelated patch: %+v", rec.Key)
	}
	// Unknown group: refused, nothing changes (not even the name).
	bad := []string{"mg_nope"}
	newName := "should-not-stick"
	if _, err := s.Update(id, UpdateInput{Name: &newName, ModelGroups: &bad}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("unknown group: %v", err)
	}
	if rec, _ = s.Get(id); rec.Key.Name != "renamed" || join(rec.Key.AllowedModels) != "p1,y" {
		t.Fatalf("refused update leaked: %+v", rec.Key)
	}
	// Older single list alone: groups cleared, list becomes the extras.
	legacy := []string{"z"}
	if rec, err = s.Update(id, UpdateInput{AllowedModels: &legacy}); err != nil {
		t.Fatal(err)
	}
	if rec.Key.ModelGroups != nil || join(rec.Key.ExtraModels) != "z" || join(rec.Key.AllowedModels) != "z" {
		t.Fatalf("legacy patch: %+v", rec.Key)
	}
	// New fields win over the older list when both are sent.
	groups = []string{vip.ID}
	if rec, err = s.Update(id, UpdateInput{ModelGroups: &groups, AllowedModels: &legacy}); err != nil {
		t.Fatal(err)
	}
	if join(rec.Key.AllowedModels) != "v1,v2,z" {
		t.Fatalf("mixed patch: %+v", rec.Key)
	}
	// Explicitly selecting nothing lifts the restriction.
	none := []string{}
	if rec, err = s.Update(id, UpdateInput{ModelGroups: &none, ExtraModels: &none}); err != nil {
		t.Fatal(err)
	}
	if rec.Key.AllowedModels != nil || rec.Key.ModelGroups != nil || rawMetadata(t, s, id) != "{}" {
		t.Fatalf("clear: %+v", rec.Key)
	}
}

func TestModelGroupUpdateRewritesMemberKeys(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	pub := mustGroup(t, s, "Công khai", "haiku")
	k1, s1, _ := s.Create(CreateInput{Name: "vip-1", Enabled: true, ModelGroups: []string{vip.ID}})
	k2, s2, _ := s.Create(CreateInput{Name: "pub", Enabled: true, ModelGroups: []string{pub.ID}})
	k3, s3, _ := s.Create(CreateInput{Name: "vip-2", Enabled: true, ModelGroups: []string{vip.ID, pub.ID}, ExtraModels: []string{"x"}})
	_ = k2

	g, n, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{"opus", "sonnet"}})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || g.KeyCount != 2 || join(g.Models) != "opus,sonnet" {
		t.Fatalf("update: n=%d group=%+v", n, g)
	}
	for _, c := range []struct {
		secret, model string
		allowed       bool
	}{
		{s1, "sonnet", true}, {s3, "sonnet", true}, {s3, "haiku", true}, {s3, "x", true},
		{s2, "sonnet", false}, {s2, "haiku", true}, {s1, "haiku", false},
	} {
		rec, err := s.Lookup(c.secret)
		if err != nil {
			t.Fatal(err)
		}
		if ModelAllowed(rec.Key.AllowedModels, c.model) != c.allowed {
			t.Fatalf("%s / %s: allowed=%q", rec.Key.Name, c.model, rec.Key.AllowedModels)
		}
	}
	if raw := rawMetadata(t, s, k1.Key.ID); !strings.Contains(raw, `"allowedModels":["opus","sonnet"]`) {
		t.Fatalf("materialized list not stored: %s", raw)
	}
	_ = k3

	groups, err := s.ListModelGroups()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, g := range groups {
		counts[g.ID] = g.KeyCount
	}
	if counts[vip.ID] != 2 || counts[pub.ID] != 2 {
		t.Fatalf("key counts %v", counts)
	}

	// Removing a model shrinks members too.
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{"sonnet"}}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := s.Lookup(s1); ModelAllowed(rec.Key.AllowedModels, "opus") {
		t.Fatalf("removed model still allowed: %q", rec.Key.AllowedModels)
	}
}

// A group edit that would push a member past the model cap is refused as a
// whole: neither the group nor any key changes.
func TestModelGroupUpdateRespectsEffectiveCap(t *testing.T) {
	s := testService(t)
	models := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s%03d", prefix, i)
		}
		return out
	}
	a := mustGroup(t, s, "A", models("a", 300)...)
	b := mustGroup(t, s, "B", models("b", 100)...)
	if _, _, err := s.Create(CreateInput{Name: "too-big", Enabled: true, ModelGroups: []string{a.ID}, ExtraModels: models("x", 201)}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("create over cap: %v", err)
	}
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{a.ID, b.ID}})
	if err != nil {
		t.Fatal(err)
	}
	before := rawMetadata(t, s, rec.Key.ID)
	if _, _, err := s.UpdateModelGroup(b.ID, ModelGroupInput{Name: "B", Models: models("b", 201)}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("group update over cap: %v", err)
	}
	if rawMetadata(t, s, rec.Key.ID) != before {
		t.Fatal("refused group update rewrote a key")
	}
	groups, _ := s.ListModelGroups()
	for _, g := range groups {
		if g.ID == b.ID && len(g.Models) != 100 {
			t.Fatalf("refused group update changed the group: %d models", len(g.Models))
		}
	}
}

func TestModelGroupDeleteRefusedWhileInUse(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{vip.ID}, ExtraModels: []string{"haiku"}})
	if err != nil {
		t.Fatal(err)
	}
	err = s.DeleteModelGroup(vip.ID)
	var inUse *ModelGroupInUseError
	if !errors.As(err, &inUse) || inUse.KeyCount != 1 || !errors.Is(err, ErrModelGroupInUse) {
		t.Fatalf("delete in use: %v", err)
	}
	if rec, _ = s.Get(rec.Key.ID); join(rec.Key.AllowedModels) != "haiku,opus" {
		t.Fatalf("refused delete changed the key: %+v", rec.Key)
	}
	none := []string{}
	if _, err := s.Update(rec.Key.ID, UpdateInput{ModelGroups: &none}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteModelGroup(vip.ID); err != nil {
		t.Fatalf("delete unused: %v", err)
	}
	if groups, _ := s.ListModelGroups(); len(groups) != 0 {
		t.Fatalf("group still listed: %+v", groups)
	}
}

func TestAssignModelGroups(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	pub := mustGroup(t, s, "Public", "haiku")
	legacy, legacySecret, _ := s.Create(CreateInput{Name: "legacy", Enabled: true, AllowedModels: []string{"old"}})
	open, _, _ := s.Create(CreateInput{Name: "open", Enabled: true})
	grouped, _, _ := s.Create(CreateInput{Name: "grouped", Enabled: true, ModelGroups: []string{pub.ID}})
	vipOnly, _, _ := s.Create(CreateInput{Name: "vip-only", Enabled: true, ModelGroups: []string{vip.ID}})

	openBefore := rawMetadata(t, s, open.Key.ID)
	res, err := s.AssignModelGroups([]string{legacy.Key.ID, open.Key.ID, grouped.Key.ID, grouped.Key.ID}, []string{vip.ID}, nil, AdminMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 2 || join(res.SkippedOpen) != open.Key.ID {
		t.Fatalf("add: %+v", res)
	}
	rec, _ := s.Lookup(legacySecret)
	if join(rec.Key.AllowedModels) != "old,opus" || join(rec.Key.ExtraModels) != "old" {
		t.Fatalf("legacy key keeps its models as extras: %+v", rec.Key)
	}
	if rec, _ = s.Get(grouped.Key.ID); join(rec.Key.AllowedModels) != "haiku,opus" {
		t.Fatalf("grouped key gains the group: %+v", rec.Key)
	}
	if rec, _ = s.Get(open.Key.ID); len(rec.Key.AllowedModels) != 0 || rec.Key.ModelGroups != nil {
		t.Fatalf("adding a group keeps an open key open: %+v", rec.Key)
	}
	if raw := rawMetadata(t, s, open.Key.ID); raw != openBefore {
		t.Fatalf("skipped open key was written: %s -> %s", openBefore, raw)
	}

	// Adding again changes nothing.
	if res, err = s.AssignModelGroups([]string{legacy.Key.ID}, []string{vip.ID}, nil, AdminMeta{}); err != nil || res.Updated != 0 || res.SkippedOpen != nil {
		t.Fatalf("idempotent add: %+v err=%v", res, err)
	}

	// Removing VIP would leave "vip-only" with nothing: the whole call is
	// refused and "grouped" (which would keep Public) is not touched either.
	groupedBefore := rawMetadata(t, s, grouped.Key.ID)
	_, err = s.AssignModelGroups([]string{grouped.Key.ID, vipOnly.Key.ID, open.Key.ID, legacy.Key.ID}, nil, []string{vip.ID}, AdminMeta{})
	var unr *WouldUnrestrictError
	if !errors.As(err, &unr) || join(unr.KeyIDs) != vipOnly.Key.ID || !errors.Is(err, ErrWouldUnrestrict) {
		t.Fatalf("would unrestrict: %v", err)
	}
	if rawMetadata(t, s, grouped.Key.ID) != groupedBefore {
		t.Fatal("refused assign wrote a key")
	}
	if rec, _ = s.Get(vipOnly.Key.ID); join(rec.Key.AllowedModels) != "opus" {
		t.Fatalf("refused assign changed the vip-only key: %+v", rec.Key)
	}

	// Swap in one call: add Public, remove VIP.
	if res, err = s.AssignModelGroups([]string{vipOnly.Key.ID}, []string{pub.ID}, []string{vip.ID}, AdminMeta{}); err != nil || res.Updated != 1 {
		t.Fatalf("swap: %+v err=%v", res, err)
	}
	if rec, _ = s.Get(vipOnly.Key.ID); join(rec.Key.AllowedModels) != "haiku" || join(rec.Key.ModelGroups) != pub.ID {
		t.Fatalf("swap result: %+v", rec.Key)
	}

	// A key with extras may lose its last group.
	if _, err = s.AssignModelGroups([]string{legacy.Key.ID}, nil, []string{vip.ID}, AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	if rec, _ = s.Get(legacy.Key.ID); join(rec.Key.AllowedModels) != "old" || rec.Key.ModelGroups != nil {
		t.Fatalf("legacy back to extras only: %+v", rec.Key)
	}
	if raw := rawMetadata(t, s, legacy.Key.ID); raw != `{"allowedModels":["old"]}` {
		t.Fatalf("key without groups must be stored the older way: %s", raw)
	}

	// An open key holds no group to remove: a remove alone leaves it alone
	// and does not report it as skipped.
	if res, err = s.AssignModelGroups([]string{open.Key.ID}, nil, []string{vip.ID}, AdminMeta{}); err != nil || res.Updated != 0 || res.SkippedOpen != nil {
		t.Fatalf("remove from open key: %+v err=%v", res, err)
	}
	// Only open keys selected: nothing is written and the call still succeeds,
	// with or without a remove next to the add.
	for name, remove := range map[string][]string{"add": nil, "swap": {vip.ID}} {
		res, err = s.AssignModelGroups([]string{open.Key.ID}, []string{pub.ID}, remove, AdminMeta{})
		if err != nil || res.Updated != 0 || join(res.SkippedOpen) != open.Key.ID {
			t.Fatalf("%s on open key only: %+v err=%v", name, res, err)
		}
	}
	if raw := rawMetadata(t, s, open.Key.ID); raw != openBefore {
		t.Fatalf("open key was written: %s -> %s", openBefore, raw)
	}

	for name, call := range map[string]func() error{
		"no keys":   func() error { _, err := s.AssignModelGroups(nil, []string{vip.ID}, nil, AdminMeta{}); return err },
		"no groups": func() error { _, err := s.AssignModelGroups([]string{open.Key.ID}, nil, nil, AdminMeta{}); return err },
		"unknown key": func() error {
			_, err := s.AssignModelGroups([]string{"nope"}, []string{vip.ID}, nil, AdminMeta{})
			return err
		},
		"unknown group": func() error {
			_, err := s.AssignModelGroups([]string{open.Key.ID}, []string{"mg_nope"}, nil, AdminMeta{})
			return err
		},
		"add+remove": func() error {
			_, err := s.AssignModelGroups([]string{open.Key.ID}, []string{vip.ID}, []string{vip.ID}, AdminMeta{})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
}

// One bulk add over open and restricted keys: the restricted keys change, the
// open ones are listed as skipped and keep their metadata exactly, including
// fields this code does not own and group fields left without allowedModels.
func TestAssignModelGroupsMixedOpenAndRestricted(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	pub := mustGroup(t, s, "Public", "haiku")
	openA, _, _ := s.Create(CreateInput{Name: "open-a", Enabled: true})
	openB, openBSecret, _ := s.Create(CreateInput{Name: "open-b", Enabled: true})
	staleMeta := `{"note":"keep","modelGroups":["` + vip.ID + `"]}`
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata=? WHERE id=?`, staleMeta, openB.Key.ID); err != nil {
		t.Fatal(err)
	}
	vipOnly, _, _ := s.Create(CreateInput{Name: "vip-only", Enabled: true, ModelGroups: []string{vip.ID}})
	legacy, _, _ := s.Create(CreateInput{Name: "legacy", Enabled: true, AllowedModels: []string{"old"}})
	openABefore := rawMetadata(t, s, openA.Key.ID)

	res, err := s.AssignModelGroups([]string{openA.Key.ID, vipOnly.Key.ID, openB.Key.ID, legacy.Key.ID}, []string{pub.ID}, []string{vip.ID}, AdminMeta{})
	if err != nil {
		t.Fatal(err)
	}
	wantSkipped := []string{openA.Key.ID, openB.Key.ID}
	slices.Sort(wantSkipped)
	if res.Updated != 2 || !slices.Equal(res.SkippedOpen, wantSkipped) {
		t.Fatalf("mixed: %+v want skipped %v", res, wantSkipped)
	}
	if got, _ := s.Get(vipOnly.Key.ID); join(got.Key.AllowedModels) != "haiku" || join(got.Key.ModelGroups) != pub.ID {
		t.Fatalf("restricted key swapped: %+v", got.Key)
	}
	if got, _ := s.Get(legacy.Key.ID); join(got.Key.AllowedModels) != "haiku,old" || join(got.Key.ExtraModels) != "old" {
		t.Fatalf("legacy key gains the group: %+v", got.Key)
	}
	if raw := rawMetadata(t, s, openA.Key.ID); raw != openABefore {
		t.Fatalf("open key A was written: %s -> %s", openABefore, raw)
	}
	if raw := rawMetadata(t, s, openB.Key.ID); raw != staleMeta {
		t.Fatalf("open key B was written: %s", raw)
	}
	if got, _ := s.Lookup(openBSecret); len(got.Key.AllowedModels) != 0 {
		t.Fatalf("open key B must still allow every model: %+v", got.Key)
	}
}

func TestModelGroupPerKeyLimit(t *testing.T) {
	s := testService(t)
	var ids []string
	for i := 0; i <= maxModelGroupsPerKey; i++ {
		ids = append(ids, mustGroup(t, s, fmt.Sprintf("g%02d", i), "m1").ID)
	}
	if _, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: ids}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("too many groups on create: %v", err)
	}
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: ids[:maxModelGroupsPerKey]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignModelGroups([]string{rec.Key.ID}, ids[maxModelGroupsPerKey:], nil, AdminMeta{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("too many groups on assign: %v", err)
	}
}

func TestModelGroupListFilter(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	pub := mustGroup(t, s, "Public", "haiku")
	a, _, _ := s.Create(CreateInput{Name: "a", Enabled: true, ModelGroups: []string{vip.ID}})
	_, _, _ = s.Create(CreateInput{Name: "b", Enabled: true, ModelGroups: []string{pub.ID}})
	c, _, _ := s.Create(CreateInput{Name: "c", Enabled: true, ModelGroups: []string{vip.ID, pub.ID}})
	_, _, _ = s.Create(CreateInput{Name: "d", Enabled: true})

	got, total, err := s.List(ListQuery{ModelGroup: vip.ID, Sort: "name"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 || got[0].Key.ID != a.Key.ID || got[1].Key.ID != c.Key.ID {
		t.Fatalf("filter: total=%d got=%d", total, len(got))
	}
	if _, total, _ = s.List(ListQuery{ModelGroup: "mg_nope"}); total != 0 {
		t.Fatalf("unknown group filter: total=%d", total)
	}
}

// Fields this code does not own survive every rewrite of the model selection.
func TestModelGroupKeepsOtherMetadata(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	pub := mustGroup(t, s, "Public", "haiku")
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata='{"note":"keep","n":1}' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	keep := func(step string) {
		t.Helper()
		if raw := rawMetadata(t, s, id); !strings.Contains(raw, `"note":"keep"`) || !strings.Contains(raw, `"n":1`) {
			t.Fatalf("%s dropped a field: %s", step, raw)
		}
	}
	groups := []string{vip.ID}
	if _, err := s.Update(id, UpdateInput{ModelGroups: &groups}); err != nil {
		t.Fatal(err)
	}
	keep("key update")
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{"opus", "sonnet"}}); err != nil {
		t.Fatal(err)
	}
	keep("group update")
	if _, err := s.AssignModelGroups([]string{id}, []string{pub.ID}, []string{vip.ID}, AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	keep("assign")
	none := []string{}
	if _, err := s.Update(id, UpdateInput{ModelGroups: &none, ExtraModels: &none}); err != nil {
		t.Fatal(err)
	}
	keep("clear")
}

// allowedModels alone decides whether a key is restricted. Group fields left
// behind without it (an older binary cleared the list) are ignored, and the
// key is no member of those groups.
func TestModelGroupFieldsWithoutAllowedModelsIgnored(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{vip.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata=? WHERE id=?`, `{"modelGroups":["`+vip.ID+`"]}`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	if rec, err = s.Get(rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	if rec.Key.AllowedModels != nil || rec.Key.ModelGroups != nil {
		t.Fatalf("stale group fields: %+v", rec.Key)
	}
	if err := s.DeleteModelGroup(vip.ID); err != nil {
		t.Fatalf("a key without allowedModels does not hold the group: %v", err)
	}
}

// Unreadable group fields fail closed like an unreadable allowedModels.
func TestModelGroupCorruptMetadataFailsClosed(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	rec, secret, err := s.Create(CreateInput{Name: "bad", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE api_keys SET metadata='{"allowedModels":["opus"],"modelGroups":"x"}' WHERE id=?`, rec.Key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(secret); err == nil {
		t.Fatal("authenticate must fail when the model selection is unreadable")
	}
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{"opus", "sonnet"}}); err == nil {
		t.Fatal("group update must not go ahead when a key's groups are unreadable")
	}
	if err := s.DeleteModelGroup(vip.ID); err == nil {
		t.Fatal("group delete must not go ahead when a key's groups are unreadable")
	}
	if groups, err := s.ListModelGroups(); err != nil || len(groups) != 1 || groups[0].KeyCount != 0 {
		t.Fatalf("listing skips the unreadable key: %+v err=%v", groups, err)
	}
}

// Sending only one of modelGroups / extraModels must not lift a restriction by
// leaving the key with nothing; lifting takes both fields sent empty or the
// older allowedModels sent empty.
func TestModelGroupPartialUpdateCannotUnrestrict(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	grouped, _, _ := s.Create(CreateInput{Name: "grouped", Enabled: true, ModelGroups: []string{vip.ID}})
	legacy, _, _ := s.Create(CreateInput{Name: "legacy", Enabled: true, AllowedModels: []string{"a", "b"}})
	open, _, _ := s.Create(CreateInput{Name: "open", Enabled: true})
	none := []string{}

	refused := func(id string, in UpdateInput) {
		t.Helper()
		before := rawMetadata(t, s, id)
		_, err := s.Update(id, in)
		var unr *WouldUnrestrictError
		if !errors.As(err, &unr) || join(unr.KeyIDs) != id || !errors.Is(err, ErrWouldUnrestrict) {
			t.Fatalf("partial update must be refused: %v", err)
		}
		if rawMetadata(t, s, id) != before {
			t.Fatal("refused update wrote metadata")
		}
	}
	name := "renamed"
	refused(grouped.Key.ID, UpdateInput{Name: &name, ModelGroups: &none})
	if rec, _ := s.Get(grouped.Key.ID); rec.Key.Name != "grouped" {
		t.Fatalf("refused update renamed the key: %q", rec.Key.Name)
	}
	refused(legacy.Key.ID, UpdateInput{ExtraModels: &none})

	// An open key stays open; a partial patch that leaves something is fine.
	if rec, err := s.Update(open.Key.ID, UpdateInput{ModelGroups: &none}); err != nil || rec.Key.AllowedModels != nil {
		t.Fatalf("open key partial patch: %+v err=%v", rec.Key, err)
	}
	if rec, err := s.Update(legacy.Key.ID, UpdateInput{ModelGroups: &none}); err != nil || join(rec.Key.AllowedModels) != "a,b" {
		t.Fatalf("legacy key keeps its extras: %+v err=%v", rec.Key, err)
	}

	// Explicit lifts still work.
	if rec, err := s.Update(grouped.Key.ID, UpdateInput{ModelGroups: &none, ExtraModels: &none}); err != nil || rec.Key.AllowedModels != nil {
		t.Fatalf("both empty: %+v err=%v", rec.Key, err)
	}
	if rec, err := s.Update(legacy.Key.ID, UpdateInput{AllowedModels: &none}); err != nil || rec.Key.AllowedModels != nil {
		t.Fatalf("older list empty: %+v err=%v", rec.Key, err)
	}
}

// A sent list with entries that are all blank is an error, not "nothing
// selected" (which means every model). The older allowedModels field keeps
// its old behaviour.
func TestModelGroupBlankListsRejected(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "opus")
	blank, empty := []string{" "}, []string{""}
	for name, in := range map[string]CreateInput{
		"groups": {Name: "k", Enabled: true, ModelGroups: blank},
		"extras": {Name: "k", Enabled: true, ExtraModels: empty},
		"both":   {Name: "k", Enabled: true, ModelGroups: blank, ExtraModels: empty},
	} {
		if _, _, err := s.Create(in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("create %s: err=%v", name, err)
		}
		if _, err := s.CreateBatch(2, in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("batch %s: err=%v", name, err)
		}
	}
	if _, total, _ := s.List(ListQuery{}); total != 0 {
		t.Fatalf("refused creates stored %d keys", total)
	}

	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{vip.ID}})
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]UpdateInput{
		"groups": {ModelGroups: &blank},
		"extras": {ExtraModels: &empty},
		"both":   {ModelGroups: &blank, ExtraModels: &empty},
	} {
		if _, err := s.Update(rec.Key.ID, in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("update %s: err=%v", name, err)
		}
	}
	if got, _ := s.Get(rec.Key.ID); join(got.Key.AllowedModels) != "opus" {
		t.Fatalf("refused updates changed the key: %+v", got.Key)
	}
	if _, _, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{" ", ""}}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("group update with blank models: %v", err)
	}

	old, _, err := s.Create(CreateInput{Name: "old", Enabled: true, AllowedModels: []string{" "}})
	if err != nil || old.Key.AllowedModels != nil {
		t.Fatalf("older allowedModels keeps its behaviour: %+v err=%v", old.Key, err)
	}
}

// A binary from before model groups edits only allowedModels and keeps the
// other metadata fields. Such an edit is the key's real list: later group
// changes must not rebuild the key from the stale groups.
func TestModelGroupEditByOlderBinaryKept(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "v1", "v2")
	pub := mustGroup(t, s, "Public", "p1")
	narrowed := func(name string) Record {
		t.Helper()
		rec, _, err := s.Create(CreateInput{Name: name, Enabled: true, ModelGroups: []string{vip.ID}})
		if err != nil {
			t.Fatal(err)
		}
		// What the older binary writes when it narrows the key to [v1].
		meta := `{"allowedModels":["v1"],"modelGroups":["` + vip.ID + `"],"note":"keep"}`
		if _, err := s.db.Exec(`UPDATE api_keys SET metadata=? WHERE id=?`, meta, rec.Key.ID); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	stale := narrowed("stale")
	if got, _ := s.Get(stale.Key.ID); join(got.Key.AllowedModels) != "v1" || got.Key.ModelGroups != nil || join(got.Key.ExtraModels) != "v1" {
		t.Fatalf("narrowed key must read as its single list: %+v", got.Key)
	}
	member, memberSecret, _ := s.Create(CreateInput{Name: "member", Enabled: true, ModelGroups: []string{vip.ID}})

	_, n, err := s.UpdateModelGroup(vip.ID, ModelGroupInput{Name: "VIP", Models: []string{"v1", "v2", "v3"}})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("only the real member is rebuilt: keysUpdated=%d", n)
	}
	if got, _ := s.Get(stale.Key.ID); join(got.Key.AllowedModels) != "v1" || got.Key.ModelGroups != nil || join(got.Key.ExtraModels) != "v1" {
		t.Fatalf("narrowed key was rebuilt from stale groups: %+v", got.Key)
	}
	if raw := rawMetadata(t, s, stale.Key.ID); raw != `{"allowedModels":["v1"],"note":"keep"}` {
		t.Fatalf("narrowed key must be stored as a single-list key: %s", raw)
	}
	if got, _ := s.Lookup(memberSecret); join(got.Key.AllowedModels) != "v1,v2,v3" {
		t.Fatalf("real member: %+v", got.Key)
	}
	_ = member

	// Assign: the stale key is taken as its single list before the change.
	viaAssign := narrowed("assign")
	if _, err := s.AssignModelGroups([]string{viaAssign.Key.ID}, []string{pub.ID}, nil, AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(viaAssign.Key.ID); join(got.Key.AllowedModels) != "p1,v1" || join(got.Key.ModelGroups) != pub.ID || join(got.Key.ExtraModels) != "v1" {
		t.Fatalf("assign on narrowed key: %+v", got.Key)
	}
	viaRemove := narrowed("remove")
	if res, err := s.AssignModelGroups([]string{viaRemove.Key.ID}, nil, []string{vip.ID}, AdminMeta{}); err != nil || res.Updated != 1 {
		t.Fatalf("remove stale group: %+v err=%v", res, err)
	}
	if got, _ := s.Get(viaRemove.Key.ID); join(got.Key.AllowedModels) != "v1" || got.Key.ModelGroups != nil {
		t.Fatalf("remove on narrowed key: %+v", got.Key)
	}

	// Partial PUT: the omitted field comes from the reconciled selection.
	viaPut := narrowed("put")
	groups := []string{pub.ID}
	if got, err := s.Update(viaPut.Key.ID, UpdateInput{ModelGroups: &groups}); err != nil || join(got.Key.AllowedModels) != "p1,v1" {
		t.Fatalf("partial PUT on narrowed key: %+v err=%v", got.Key, err)
	}
	viaPut2 := narrowed("put2")
	extras := []string{"x"}
	if got, err := s.Update(viaPut2.Key.ID, UpdateInput{ExtraModels: &extras}); err != nil || join(got.Key.AllowedModels) != "x" || got.Key.ModelGroups != nil {
		t.Fatalf("partial extras PUT on narrowed key must not bring VIP back: %+v err=%v", got.Key, err)
	}
}

// An admin page from before model groups sends only allowedModels on every
// save. The same list keeps the key's groups; a different one replaces them.
func TestModelGroupLegacyResaveKeepsGroups(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "v1", "v2")
	rec, _, err := s.Create(CreateInput{Name: "k", Enabled: true, ModelGroups: []string{vip.ID}, ExtraModels: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	id := rec.Key.ID
	same := []string{" x", "v2", "v1", "v2"}
	if rec, err = s.Update(id, UpdateInput{AllowedModels: &same}); err != nil {
		t.Fatal(err)
	}
	if join(rec.Key.ModelGroups) != vip.ID || join(rec.Key.ExtraModels) != "x" || join(rec.Key.AllowedModels) != "v1,v2,x" {
		t.Fatalf("unchanged legacy list dropped the groups: %+v", rec.Key)
	}
	narrower := []string{"v1"}
	if rec, err = s.Update(id, UpdateInput{AllowedModels: &narrower}); err != nil {
		t.Fatal(err)
	}
	if rec.Key.ModelGroups != nil || join(rec.Key.ExtraModels) != "v1" || join(rec.Key.AllowedModels) != "v1" {
		t.Fatalf("changed legacy list: %+v", rec.Key)
	}
	none := []string{}
	if rec, err = s.Update(id, UpdateInput{AllowedModels: &none}); err != nil || rec.Key.AllowedModels != nil {
		t.Fatalf("empty legacy list must still lift the restriction: %+v err=%v", rec.Key, err)
	}
}

// Keys deleted after they were selected refuse the whole call and are listed.
func TestAssignModelGroupsUnknownKeys(t *testing.T) {
	s := testService(t)
	vip := mustGroup(t, s, "VIP", "v1")
	pub := mustGroup(t, s, "Public", "p1")
	keep, _, err := s.Create(CreateInput{Name: "keep", Enabled: true, ModelGroups: []string{vip.ID}})
	if err != nil {
		t.Fatal(err)
	}
	gone, _, err := s.Create(CreateInput{Name: "gone", Enabled: true, ModelGroups: []string{vip.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(gone.Key.ID, AdminMeta{}); err != nil {
		t.Fatal(err)
	}
	_, err = s.AssignModelGroups([]string{keep.Key.ID, gone.Key.ID}, []string{pub.ID}, nil, AdminMeta{})
	var unknown *UnknownKeysError
	if !errors.As(err, &unknown) || !errors.Is(err, ErrInvalidInput) || join(unknown.KeyIDs) != gone.Key.ID {
		t.Fatalf("assign with a deleted key: %v", err)
	}
	if got, _ := s.Get(keep.Key.ID); join(got.Key.ModelGroups) != vip.ID {
		t.Fatalf("refused assign changed a key: %+v", got.Key)
	}
}
