package apikey

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// A model group is a named, reusable list of model names. A key holds any
// number of groups plus individually allowed ("extra") models; what it may
// call is the union. The union is materialized into the key's allowedModels
// metadata field, the only field the request gate (and an older binary rolled
// back onto the same database) reads, so a group edit rewrites every member
// key in the same transaction.

// Bounds for model groups.
const (
	maxModelGroups           = 200
	maxModelGroupsPerKey     = 50
	maxModelGroupNameRunes   = 64
	maxModelGroupDescription = 240
)

// api_keys.metadata fields that record how the key's list was chosen.
const (
	metadataModelGroups = "modelGroups"
	metadataExtraModels = "extraModels"
)

// ModelGroup is a stored model group. KeyCount is how many keys hold it; it is
// filled by the list and update calls.
type ModelGroup struct {
	ID          string
	Name        string
	Description string
	Models      []string
	KeyCount    int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ModelGroupInput is the full set of editable group fields.
type ModelGroupInput struct {
	Name        string
	Description string
	Models      []string
}

// sqlQueryer is the read side shared by *sql.DB and *sql.Tx.
type sqlQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// keyModelAccess is a key's model selection as stored in its metadata.
// Allowed is the effective list; Groups and Extras are what the administrator
// picked. A key without groups has Extras equal to Allowed.
type keyModelAccess struct {
	Allowed []string
	Groups  []string
	Extras  []string
}

// modelAccessFromMetadata reads a key's model selection. Metadata written
// before groups existed carries only allowedModels; those models become the
// extras. allowedModels alone decides whether the key is restricted: when it
// is absent the key may call every model and any group fields left behind
// are ignored. A field that does not parse is an error, never "no
// restriction".
func modelAccessFromMetadata(raw string) (keyModelAccess, error) {
	meta, err := decodeMetadata(raw)
	if err != nil {
		return keyModelAccess{}, err
	}
	var a keyModelAccess
	list, err := metadataStringList(meta, metadataAllowedModels)
	if err != nil {
		return keyModelAccess{}, err
	}
	if a.Allowed, err = NormalizeAllowedModels(list); err != nil {
		return keyModelAccess{}, err
	}
	if len(a.Allowed) == 0 {
		return keyModelAccess{}, nil
	}
	_, hasGroups := meta[metadataModelGroups]
	_, hasExtras := meta[metadataExtraModels]
	if !hasGroups && !hasExtras {
		a.Extras = a.Allowed
		return a, nil
	}
	groups, err := metadataStringList(meta, metadataModelGroups)
	if err != nil {
		return keyModelAccess{}, err
	}
	a.Groups = normalizeIDList(groups)
	extras, err := metadataStringList(meta, metadataExtraModels)
	if err != nil {
		return keyModelAccess{}, err
	}
	if a.Extras, err = NormalizeAllowedModels(extras); err != nil {
		return keyModelAccess{}, err
	}
	return a, nil
}

func metadataStringList(meta map[string]json.RawMessage, field string) ([]string, error) {
	v, ok := meta[field]
	if !ok {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(v, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return list, nil
}

// withModelAccess returns raw metadata with the model selection replaced and
// every other field kept. A key without groups is written the way it was
// before groups existed (allowedModels only), so an older binary sees exactly
// what it wrote. An empty Allowed removes all three fields.
func withModelAccess(raw string, a keyModelAccess) (string, error) {
	meta, err := decodeMetadata(raw)
	if err != nil {
		return "", err
	}
	delete(meta, metadataAllowedModels)
	delete(meta, metadataModelGroups)
	delete(meta, metadataExtraModels)
	set := func(field string, list []string) error {
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		meta[field] = b
		return nil
	}
	if len(a.Allowed) > 0 {
		if err := set(metadataAllowedModels, a.Allowed); err != nil {
			return "", err
		}
		if len(a.Groups) > 0 {
			if err := set(metadataModelGroups, a.Groups); err != nil {
				return "", err
			}
			if len(a.Extras) > 0 {
				if err := set(metadataExtraModels, a.Extras); err != nil {
					return "", err
				}
			}
		}
	}
	out, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// normalizeIDList trims, drops blanks, de-duplicates and sorts ids. It returns
// nil for an empty result.
func normalizeIDList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// materializeModels returns the effective list for groups plus extras. Every
// group must be in byID. A non-empty selection never yields an empty list:
// that would read as "every model".
func materializeModels(groups, extras []string, byID map[string][]string) ([]string, error) {
	var all []string
	for _, id := range groups {
		models, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: unknown model group %q", ErrInvalidInput, id)
		}
		all = append(all, models...)
	}
	all = append(all, extras...)
	eff, err := NormalizeAllowedModels(all)
	if err != nil {
		return nil, err
	}
	if len(eff) == 0 && (len(groups) > 0 || len(extras) > 0) {
		return nil, fmt.Errorf("%w: the selected model groups contain no models", ErrInvalidInput)
	}
	return eff, nil
}

// reconcileAccess checks a key's stored selection against the group
// definitions byID as they were before the write in progress. A binary from
// before model groups edits only allowedModels and leaves modelGroups and
// extraModels behind, so when allowedModels is not what those fields
// materialize to, the stored list is the truth: the key is treated as a
// single-list key (no groups, extras = allowedModels). Rebuilding it from the
// stale groups instead would widen it past what the administrator set.
func reconcileAccess(a keyModelAccess, byID map[string][]string) keyModelAccess {
	eff, err := materializeModels(a.Groups, a.Extras, byID)
	if err == nil && slices.Equal(eff, a.Allowed) {
		return a
	}
	return keyModelAccess{Allowed: a.Allowed, Extras: a.Allowed}
}

// reconciledAccess reads a key's selection from its metadata and checks it
// against the current group definitions (see reconcileAccess). The groups are
// loaded only when the key holds one.
func reconciledAccess(q sqlQueryer, raw string) (keyModelAccess, error) {
	stored, err := modelAccessFromMetadata(raw)
	if err != nil {
		return keyModelAccess{}, fmt.Errorf("metadata: %w", err)
	}
	var byID map[string][]string
	if len(stored.Groups) > 0 {
		defs, err := loadModelGroups(q)
		if err != nil {
			return keyModelAccess{}, err
		}
		byID = groupModelIndex(defs)
	}
	return reconcileAccess(stored, byID), nil
}

// sameAccess reports whether two selections store the same metadata.
func sameAccess(a, b keyModelAccess) bool {
	return slices.Equal(a.Allowed, b.Allowed) && slices.Equal(a.Groups, b.Groups) && slices.Equal(a.Extras, b.Extras)
}

// RequireNonBlank refuses a sent list that has entries of which none survives
// trimming. Such a list would normalize to "nothing selected", which for a
// key means every model, so [" "] is an error rather than a silent lift.
func RequireNonBlank(field string, list []string) error {
	if len(list) == 0 {
		return nil
	}
	for _, v := range list {
		if strings.TrimSpace(v) != "" {
			return nil
		}
	}
	return fmt.Errorf("%w: %s holds only blank entries", ErrInvalidInput, field)
}

// requireNonBlankSelection applies RequireNonBlank to the two selection fields
// of a request. A nil list was not sent and is not checked.
func requireNonBlankSelection(groups, extras []string) error {
	if err := RequireNonBlank("modelGroups", groups); err != nil {
		return err
	}
	return RequireNonBlank("extraModels", extras)
}

// resolveKeyAccess validates a requested selection and materializes it. Run
// it inside the transaction that writes the key so the groups it reads are
// the ones the key is stored against.
func resolveKeyAccess(q sqlQueryer, groups, extras []string) (keyModelAccess, error) {
	g := normalizeIDList(groups)
	if len(g) > maxModelGroupsPerKey {
		return keyModelAccess{}, fmt.Errorf("%w: a key may hold at most %d model groups", ErrInvalidInput, maxModelGroupsPerKey)
	}
	ex, err := NormalizeAllowedModels(extras)
	if err != nil {
		return keyModelAccess{}, err
	}
	if len(g) == 0 {
		return keyModelAccess{Allowed: ex, Extras: ex}, nil
	}
	all, err := loadModelGroups(q)
	if err != nil {
		return keyModelAccess{}, err
	}
	eff, err := materializeModels(g, ex, groupModelIndex(all))
	if err != nil {
		return keyModelAccess{}, err
	}
	return keyModelAccess{Allowed: eff, Groups: g, Extras: ex}, nil
}

// loadModelGroups returns every group sorted by name (case-insensitive).
func loadModelGroups(q sqlQueryer) ([]ModelGroup, error) {
	rows, err := q.Query(`SELECT id, name, description, models, created_at, updated_at FROM model_groups`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelGroup
	for rows.Next() {
		var g ModelGroup
		var models string
		var created, updated int64
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &models, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(models), &g.Models); err != nil {
			return nil, fmt.Errorf("model group %s: models: %w", g.ID, err)
		}
		g.CreatedAt = time.Unix(created, 0).UTC()
		g.UpdatedAt = time.Unix(updated, 0).UTC()
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func groupModelIndex(groups []ModelGroup) map[string][]string {
	byID := make(map[string][]string, len(groups))
	for _, g := range groups {
		byID[g.ID] = g.Models
	}
	return byID
}

// keyAccessRow is one key's raw metadata and parsed model selection.
type keyAccessRow struct {
	id     string
	raw    string
	access keyModelAccess
}

// scanKeyAccess reads every key's model selection. With strict, a key whose
// metadata does not parse is an error: a write that cannot tell whether the
// key holds a group must not go ahead. Otherwise such keys are skipped.
func scanKeyAccess(q sqlQueryer, strict bool) ([]keyAccessRow, error) {
	rows, err := q.Query(`SELECT id, metadata FROM api_keys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []keyAccessRow
	for rows.Next() {
		var r keyAccessRow
		if err := rows.Scan(&r.id, &r.raw); err != nil {
			return nil, err
		}
		a, err := modelAccessFromMetadata(r.raw)
		if err != nil {
			if strict {
				return nil, fmt.Errorf("api key %s: metadata: %w", r.id, err)
			}
			continue
		}
		r.access = a
		out = append(out, r)
	}
	return out, rows.Err()
}

// normalizeModelGroupInput trims and checks the editable fields.
func normalizeModelGroupInput(in ModelGroupInput) (ModelGroupInput, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ModelGroupInput{}, fmt.Errorf("%w: model group name is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(name) > maxModelGroupNameRunes {
		return ModelGroupInput{}, fmt.Errorf("%w: model group name longer than %d characters", ErrInvalidInput, maxModelGroupNameRunes)
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > maxModelGroupDescription {
		return ModelGroupInput{}, fmt.Errorf("%w: model group description longer than %d characters", ErrInvalidInput, maxModelGroupDescription)
	}
	models, err := NormalizeAllowedModels(in.Models)
	if err != nil {
		return ModelGroupInput{}, err
	}
	if len(models) == 0 {
		return ModelGroupInput{}, fmt.Errorf("%w: a model group needs at least one model", ErrInvalidInput)
	}
	return ModelGroupInput{Name: name, Description: desc, Models: models}, nil
}

// nameTaken reports whether another group (not exceptID) already uses name,
// compared case-insensitively. The unique index only folds ASCII, so the
// check is done here for every script.
func nameTaken(groups []ModelGroup, name, exceptID string) bool {
	for _, g := range groups {
		if g.ID != exceptID && strings.EqualFold(g.Name, name) {
			return true
		}
	}
	return false
}

func newModelGroupID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("model group id: %w", err)
	}
	return "mg_" + hex.EncodeToString(buf), nil
}

// ListModelGroups returns every group sorted by name, with how many keys hold
// each.
func (s *Service) ListModelGroups() ([]ModelGroup, error) {
	if s == nil {
		return nil, ErrUnavailable
	}
	groups, err := loadModelGroups(s.db)
	if err != nil {
		return nil, err
	}
	keys, err := scanKeyAccess(s.db, false)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, k := range keys {
		for _, id := range k.access.Groups {
			counts[id]++
		}
	}
	for i := range groups {
		groups[i].KeyCount = counts[groups[i].ID]
	}
	if groups == nil {
		groups = []ModelGroup{}
	}
	return groups, nil
}

// CreateModelGroup stores a new group.
func (s *Service) CreateModelGroup(in ModelGroupInput) (ModelGroup, error) {
	if s == nil {
		return ModelGroup{}, ErrUnavailable
	}
	in, err := normalizeModelGroupInput(in)
	if err != nil {
		return ModelGroup{}, err
	}
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.Begin()
	if err != nil {
		return ModelGroup{}, err
	}
	defer tx.Rollback()
	existing, err := loadModelGroups(tx)
	if err != nil {
		return ModelGroup{}, err
	}
	if len(existing) >= maxModelGroups {
		return ModelGroup{}, fmt.Errorf("%w: at most %d model groups", ErrInvalidInput, maxModelGroups)
	}
	if nameTaken(existing, in.Name, "") {
		return ModelGroup{}, ErrModelGroupNameTaken
	}
	id, err := newModelGroupID()
	if err != nil {
		return ModelGroup{}, err
	}
	models, err := json.Marshal(in.Models)
	if err != nil {
		return ModelGroup{}, err
	}
	if _, err := tx.Exec(`INSERT INTO model_groups(id, name, description, models, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		id, in.Name, in.Description, string(models), now.Unix(), now.Unix()); err != nil {
		if isUniqueErr(err) {
			return ModelGroup{}, ErrModelGroupNameTaken
		}
		return ModelGroup{}, err
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return ModelGroup{}, err
	}
	return ModelGroup{ID: id, Name: in.Name, Description: in.Description, Models: in.Models, CreatedAt: now, UpdatedAt: now}, nil
}

// UpdateModelGroup replaces a group's fields and, in the same transaction,
// rewrites the effective model list of every key that holds it. A key whose
// list was edited outside its groups (see reconcileAccess, checked against the
// definitions before this edit) is not rebuilt: it keeps its list and stops
// being a member. It returns the group (with KeyCount) and how many member
// keys were rewritten.
func (s *Service) UpdateModelGroup(id string, in ModelGroupInput) (ModelGroup, int, error) {
	if s == nil {
		return ModelGroup{}, 0, ErrUnavailable
	}
	in, err := normalizeModelGroupInput(in)
	if err != nil {
		return ModelGroup{}, 0, err
	}
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.Begin()
	if err != nil {
		return ModelGroup{}, 0, err
	}
	defer tx.Rollback()
	groups, err := loadModelGroups(tx)
	if err != nil {
		return ModelGroup{}, 0, err
	}
	idx := slices.IndexFunc(groups, func(g ModelGroup) bool { return g.ID == id })
	if idx < 0 {
		return ModelGroup{}, 0, ErrModelGroupNotFound
	}
	if nameTaken(groups, in.Name, id) {
		return ModelGroup{}, 0, ErrModelGroupNameTaken
	}
	models, err := json.Marshal(in.Models)
	if err != nil {
		return ModelGroup{}, 0, err
	}
	if _, err := tx.Exec(`UPDATE model_groups SET name=?, description=?, models=?, updated_at=? WHERE id=?`,
		in.Name, in.Description, string(models), now.Unix(), id); err != nil {
		if isUniqueErr(err) {
			return ModelGroup{}, 0, ErrModelGroupNameTaken
		}
		return ModelGroup{}, 0, err
	}
	before := groupModelIndex(groups)
	g := groups[idx]
	g.Name, g.Description, g.Models, g.UpdatedAt = in.Name, in.Description, in.Models, now
	groups[idx] = g
	after := groupModelIndex(groups)

	keys, err := scanKeyAccess(tx, true)
	if err != nil {
		return ModelGroup{}, 0, err
	}
	updated := 0
	for _, k := range keys {
		if !slices.Contains(k.access.Groups, id) {
			continue
		}
		access := reconcileAccess(k.access, before)
		if slices.Contains(access.Groups, id) {
			eff, err := materializeModels(access.Groups, access.Extras, after)
			if err != nil {
				return ModelGroup{}, 0, fmt.Errorf("api key %s: %w", k.id, err)
			}
			access.Allowed = eff
			updated++
		}
		// Otherwise the key's list was edited outside its groups: it keeps
		// that list and is stored as a single-list key, no longer a member.
		meta, err := withModelAccess(k.raw, access)
		if err != nil {
			return ModelGroup{}, 0, fmt.Errorf("api key %s: metadata: %w", k.id, err)
		}
		if _, err := tx.Exec(`UPDATE api_keys SET metadata=?, updated_at=? WHERE id=?`, meta, now.Unix(), k.id); err != nil {
			return ModelGroup{}, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return ModelGroup{}, 0, err
	}
	g.KeyCount = updated
	return g, updated, nil
}

// DeleteModelGroup removes a group no key holds. A group in use is refused
// with *ModelGroupInUseError: removing it would silently shrink or lift those
// keys' access.
func (s *Service) DeleteModelGroup(id string) error {
	if s == nil {
		return ErrUnavailable
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	if err := tx.QueryRow(`SELECT 1 FROM model_groups WHERE id=?`, id).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrModelGroupNotFound
		}
		return err
	}
	keys, err := scanKeyAccess(tx, true)
	if err != nil {
		return err
	}
	inUse := 0
	for _, k := range keys {
		if slices.Contains(k.access.Groups, id) {
			inUse++
		}
	}
	if inUse > 0 {
		return &ModelGroupInUseError{KeyCount: inUse}
	}
	if _, err := tx.Exec(`DELETE FROM model_groups WHERE id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return err
	}
	return nil
}

// AssignResult is the outcome of a bulk assignment. Updated counts the keys
// actually written. SkippedOpen lists (sorted) the selected keys that may call
// every model and were left that way because the call added groups.
type AssignResult struct {
	Updated     int
	SkippedOpen []string
}

// AssignModelGroups adds and removes groups on many keys in one transaction.
// A bulk add never narrows a key that may call every model: such keys are
// skipped with their metadata untouched and reported in SkippedOpen (a
// per-key edit is how one is restricted on purpose). Removing groups leaves
// them as they are anyway. Unknown key or group ids are invalid input. When
// any restricted key would be left with no group and no extra model (which
// means every model) the whole call is refused with *WouldUnrestrictError and
// nothing is written. A key whose list was edited outside its groups (see
// reconcileAccess) is first taken as the single list it holds. Each key whose
// selection changes records an update event in the same transaction, with
// the caller address from by.
func (s *Service) AssignModelGroups(keyIDs, add, remove []string, by AdminMeta) (AssignResult, error) {
	if s == nil {
		return AssignResult{}, ErrUnavailable
	}
	ids := normalizeIDList(keyIDs)
	if len(ids) == 0 {
		return AssignResult{}, fmt.Errorf("%w: no API keys selected", ErrInvalidInput)
	}
	addIDs, removeIDs := normalizeIDList(add), normalizeIDList(remove)
	if len(addIDs) == 0 && len(removeIDs) == 0 {
		return AssignResult{}, fmt.Errorf("%w: no model groups to add or remove", ErrInvalidInput)
	}
	for _, id := range addIDs {
		if slices.Contains(removeIDs, id) {
			return AssignResult{}, fmt.Errorf("%w: model group %q is both added and removed", ErrInvalidInput, id)
		}
	}
	now := s.now().UTC().Truncate(time.Second)
	tx, err := s.db.Begin()
	if err != nil {
		return AssignResult{}, err
	}
	defer tx.Rollback()
	groups, err := loadModelGroups(tx)
	if err != nil {
		return AssignResult{}, err
	}
	byID := groupModelIndex(groups)
	for _, id := range append(append([]string{}, addIDs...), removeIDs...) {
		if _, ok := byID[id]; !ok {
			return AssignResult{}, fmt.Errorf("%w: unknown model group %q", ErrInvalidInput, id)
		}
	}

	type write struct {
		id, meta string
		changes  *changeSet
	}
	var writes []write
	var unrestrict, skippedOpen, missing []string
	for _, kid := range ids {
		var raw string
		if err := tx.QueryRow(`SELECT metadata FROM api_keys WHERE id=?`, kid).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				missing = append(missing, kid)
				continue
			}
			return AssignResult{}, err
		}
		stored, err := modelAccessFromMetadata(raw)
		if err != nil {
			return AssignResult{}, fmt.Errorf("api key %s: metadata: %w", kid, err)
		}
		if len(stored.Allowed) == 0 {
			// The key may call every model and keeps doing so: an add would
			// narrow it, and it holds no group a remove could take away.
			if len(addIDs) > 0 {
				skippedOpen = append(skippedOpen, kid)
			}
			continue
		}
		cur := reconcileAccess(stored, byID)
		next := make([]string, 0, len(cur.Groups)+len(addIDs))
		for _, id := range cur.Groups {
			if !slices.Contains(removeIDs, id) {
				next = append(next, id)
			}
		}
		next = normalizeIDList(append(next, addIDs...))
		if len(next) == 0 && len(cur.Extras) == 0 {
			// Nothing left would mean every model: refuse the whole call.
			unrestrict = append(unrestrict, kid)
			continue
		}
		if len(next) > maxModelGroupsPerKey {
			return AssignResult{}, fmt.Errorf("%w: api key %s would hold more than %d model groups", ErrInvalidInput, kid, maxModelGroupsPerKey)
		}
		eff, err := materializeModels(next, cur.Extras, byID)
		if err != nil {
			return AssignResult{}, fmt.Errorf("api key %s: %w", kid, err)
		}
		access := keyModelAccess{Allowed: eff, Groups: next, Extras: cur.Extras}
		if sameAccess(access, stored) {
			continue
		}
		meta, err := withModelAccess(raw, access)
		if err != nil {
			return AssignResult{}, fmt.Errorf("api key %s: metadata: %w", kid, err)
		}
		// The history compares against the selection the admin page shows
		// (cur), so a write that only tidies stale group fields records none.
		changes := newChangeSet()
		diffList(changes, "modelGroups", cur.Groups, access.Groups)
		diffList(changes, "extraModels", cur.Extras, access.Extras)
		diffList(changes, "allowedModels", cur.Allowed, access.Allowed)
		writes = append(writes, write{kid, meta, changes})
	}
	if len(missing) > 0 {
		return AssignResult{}, &UnknownKeysError{KeyIDs: missing}
	}
	if len(unrestrict) > 0 {
		return AssignResult{}, &WouldUnrestrictError{KeyIDs: unrestrict}
	}
	for _, w := range writes {
		if _, err := tx.Exec(`UPDATE api_keys SET metadata=?, updated_at=? WHERE id=?`, w.meta, now.Unix(), w.id); err != nil {
			return AssignResult{}, err
		}
		if w.changes.empty() {
			continue
		}
		if _, err := insertAdminEvent(tx, AdminEvent{KeyID: w.id, TS: now.Unix(), Action: AdminActionUpdate, IP: by.ip()}, w.changes); err != nil {
			return AssignResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		ObserveSQL(err, true)
		return AssignResult{}, err
	}
	return AssignResult{Updated: len(writes), SkippedOpen: skippedOpen}, nil
}
