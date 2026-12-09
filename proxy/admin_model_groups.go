package proxy

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"kiro-go/apikey"
	"kiro-go/logger"
)

// modelGroupView is the admin JSON shape of a model group.
type modelGroupView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Models      []string `json:"models"`
	KeyCount    int      `json:"keyCount"`
	CreatedAt   int64    `json:"createdAt"`
	UpdatedAt   int64    `json:"updatedAt"`
}

func toModelGroupView(g apikey.ModelGroup) modelGroupView {
	return modelGroupView{
		ID:          g.ID,
		Name:        g.Name,
		Description: g.Description,
		Models:      nonNilStrings(g.Models),
		KeyCount:    g.KeyCount,
		CreatedAt:   g.CreatedAt.Unix(),
		UpdatedAt:   g.UpdatedAt.Unix(),
	}
}

// modelGroupRequest is the POST and PUT body; PUT replaces every field.
type modelGroupRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Models      []string `json:"models"`
}

func (req modelGroupRequest) input() apikey.ModelGroupInput {
	return apikey.ModelGroupInput{Name: req.Name, Description: req.Description, Models: req.Models}
}

// modelGroupAssignRequest is the POST /model-groups/assign body.
type modelGroupAssignRequest struct {
	KeyIDs []string `json:"keyIds"`
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
}

func writeModelGroupJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeModelGroupError maps a service error onto the admin API contract.
func writeModelGroupError(w http.ResponseWriter, err error) {
	var inUse *apikey.ModelGroupInUseError
	var unrestrict *apikey.WouldUnrestrictError
	var unknown *apikey.UnknownKeysError
	switch {
	case errors.As(err, &inUse):
		writeModelGroupJSON(w, http.StatusConflict, map[string]interface{}{
			"error": err.Error(), "code": "group_in_use", "keyCount": inUse.KeyCount,
		})
	case errors.As(err, &unrestrict):
		writeModelGroupJSON(w, http.StatusConflict, map[string]interface{}{
			"error": err.Error(), "code": "would_unrestrict", "keyIds": nonNilStrings(unrestrict.KeyIDs),
		})
	case errors.As(err, &unknown):
		writeModelGroupJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": err.Error(), "code": "unknown_keys", "keyIds": nonNilStrings(unknown.KeyIDs),
		})
	case errors.Is(err, apikey.ErrModelGroupNameTaken):
		writeModelGroupJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "name_taken"})
	case errors.Is(err, apikey.ErrModelGroupNotFound):
		writeModelGroupJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, apikey.ErrInvalidInput):
		writeModelGroupJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, apikey.ErrUnavailable):
		writeModelGroupJSON(w, http.StatusNotImplemented, map[string]string{"error": "key store unavailable"})
	default:
		logger.Warnf("[ModelGroups] %v", err)
		writeModelGroupJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

// decodeModelGroupBody reads a JSON body; a malformed one is a 400.
func decodeModelGroupBody(w http.ResponseWriter, r *http.Request, dst interface{}) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeModelGroupJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return false
	}
	return true
}

// modelGroupIDFromPath returns the {id} of /model-groups/{id}, or "" when the
// rest of the path is not a single segment.
func modelGroupIDFromPath(path string) string {
	id := strings.TrimPrefix(path, "/model-groups/")
	if id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}

// apiListModelGroups GET /admin/api/model-groups.
func (h *Handler) apiListModelGroups(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		writeKeyStoreUnavailable(w)
		return
	}
	groups, err := h.keys.ListModelGroups()
	if err != nil {
		writeModelGroupError(w, err)
		return
	}
	out := make([]modelGroupView, len(groups))
	for i, g := range groups {
		out[i] = toModelGroupView(g)
	}
	writeModelGroupJSON(w, http.StatusOK, map[string]interface{}{"groups": out})
}

// apiCreateModelGroup POST /admin/api/model-groups.
func (h *Handler) apiCreateModelGroup(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		writeKeyStoreUnavailable(w)
		return
	}
	var req modelGroupRequest
	if !decodeModelGroupBody(w, r, &req) {
		return
	}
	g, err := h.keys.CreateModelGroup(req.input())
	if err != nil {
		writeModelGroupError(w, err)
		return
	}
	writeModelGroupJSON(w, http.StatusOK, map[string]interface{}{"success": true, "group": toModelGroupView(g)})
}

// apiUpdateModelGroup PUT /admin/api/model-groups/{id}. Every key holding the
// group gets its effective model list rewritten in the same transaction.
func (h *Handler) apiUpdateModelGroup(w http.ResponseWriter, r *http.Request, id string) {
	if h.keys == nil {
		writeKeyStoreUnavailable(w)
		return
	}
	if id == "" {
		writeModelGroupError(w, apikey.ErrModelGroupNotFound)
		return
	}
	var req modelGroupRequest
	if !decodeModelGroupBody(w, r, &req) {
		return
	}
	g, updated, err := h.keys.UpdateModelGroup(id, req.input())
	if err != nil {
		writeModelGroupError(w, err)
		return
	}
	writeModelGroupJSON(w, http.StatusOK, map[string]interface{}{
		"success": true, "group": toModelGroupView(g), "keysUpdated": updated,
	})
}

// apiDeleteModelGroup DELETE /admin/api/model-groups/{id}. A group that keys
// still hold is refused with 409 group_in_use.
func (h *Handler) apiDeleteModelGroup(w http.ResponseWriter, r *http.Request, id string) {
	if h.keys == nil {
		writeKeyStoreUnavailable(w)
		return
	}
	if id == "" {
		writeModelGroupError(w, apikey.ErrModelGroupNotFound)
		return
	}
	if err := h.keys.DeleteModelGroup(id); err != nil {
		writeModelGroupError(w, err)
		return
	}
	writeModelGroupJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// apiAssignModelGroups POST /admin/api/model-groups/assign adds and removes
// groups on many keys at once. It is all or nothing: a key that would end up
// allowed every model refuses the whole call with 409 would_unrestrict. Keys
// that already allow every model are not narrowed by an add; their ids come
// back in skippedOpen, and updated counts only the keys written.
func (h *Handler) apiAssignModelGroups(w http.ResponseWriter, r *http.Request) {
	if h.keys == nil {
		writeKeyStoreUnavailable(w)
		return
	}
	var req modelGroupAssignRequest
	if !decodeModelGroupBody(w, r, &req) {
		return
	}
	res, err := h.keys.AssignModelGroups(req.KeyIDs, req.Add, req.Remove, adminMeta(r))
	if err != nil {
		writeModelGroupError(w, err)
		return
	}
	writeModelGroupJSON(w, http.StatusOK, map[string]interface{}{
		"success": true, "updated": res.Updated, "skippedOpen": nonNilStrings(res.SkippedOpen),
	})
}
