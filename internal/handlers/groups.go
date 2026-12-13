package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/store"
)

type groupPlug struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	On    *bool  `json:"on,omitempty"`
	Error string `json:"error,omitempty"`
}

type groupResponse struct {
	ID        int         `json:"id"`
	Name      string      `json:"name"`
	Icon      *string     `json:"icon"`
	IconColor *string     `json:"icon_color"`
	AlexaName *string     `json:"alexa_name"`
	On        *bool       `json:"on,omitempty"` // GET /groups: true if any plug is on
	Plugs     []groupPlug `json:"plugs"`
}

// groupRequest: plugs may be given as numbers (1) or names ("Kontor - Fönster").
// icon is an emoji or an icon name for the app ("" removes it in PATCH).
type groupRequest struct {
	Name      *string `json:"name"`
	Icon      *string `json:"icon"`
	IconColor *string `json:"icon_color"` // "#f59e0b" or "#fa0"; "" removes it in PATCH
	AlexaName *string `json:"alexa_name"` // English name Alexa recognises, e.g. "office"; "" removes it in PATCH
	Plugs     []any   `json:"plugs"`
}

var hexColor = regexp.MustCompile(`^#([0-9a-f]{3}|[0-9a-f]{6}|[0-9a-f]{8})$`)

// validColor accepts a hex colour (#rgb, #rrggbb or #rrggbbaa), stored in lower case.
func validColor(w http.ResponseWriter, s *string) (*string, bool) {
	if s == nil {
		return nil, true
	}
	v := strings.ToLower(strings.TrimSpace(*s))
	if v != "" && !hexColor.MatchString(v) {
		writeError(w, http.StatusBadRequest, errors.New(`icon_color måste vara en hexfärg, t.ex. "#f59e0b"`))
		return nil, false
	}
	return &v, true
}

// validIcon accepts up to 64 characters without control characters (an emoji or an icon name).
func validIcon(w http.ResponseWriter, s *string) (*string, bool) {
	if s == nil {
		return nil, true
	}
	v := strings.TrimSpace(*s)
	if utf8.RuneCountInString(v) > 64 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
		writeError(w, http.StatusBadRequest, errors.New("icon får vara högst 64 tecken (en emoji eller ett ikonnamn)"))
		return nil, false
	}
	return &v, true
}

// validAlexaName accepts up to 100 characters without control characters, spaces collapsed.
func validAlexaName(w http.ResponseWriter, s *string) (*string, bool) {
	if s == nil {
		return nil, true
	}
	v := strings.Join(strings.Fields(*s), " ")
	if utf8.RuneCountInString(v) > 100 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
		writeError(w, http.StatusBadRequest, errors.New("alexa_name får vara högst 100 tecken"))
		return nil, false
	}
	return &v, true
}

// errDuplicateGroup is the 409 for a group name or Alexa name that is already used.
var errDuplicateGroup = errors.New("det finns redan en grupp med det namnet eller Alexa-namnet")

// Groups handles GET /groups.
func (h Plugs) Groups(w http.ResponseWriter, r *http.Request) {
	groups, err := h.Store.ListGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	names, err := h.plugNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// Ask every plug that is in some group once, all at the same time.
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	type state struct {
		on  *bool
		err string
	}
	states := map[int]*state{}
	for _, g := range groups {
		for _, id := range g.PlugIDs {
			states[id] = &state{}
		}
	}
	var wg sync.WaitGroup
	for id, st := range states {
		p, err := h.Registry.ByID(id)
		if err != nil {
			st.err = "uttaget kan inte användas än – kontrollera ip och version"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := p.Status(ctx)
			if err != nil {
				st.err = "svarar inte"
				return
			}
			st.on = &s.On
		}()
	}
	wg.Wait()

	out := make([]groupResponse, len(groups))
	for i, g := range groups {
		out[i] = toGroupResponse(g, names)
		for j := range out[i].Plugs {
			gp := &out[i].Plugs[j]
			st := states[gp.ID]
			gp.On, gp.Error = st.on, st.err
			if st.on != nil {
				anyOn := *st.on || (out[i].On != nil && *out[i].On)
				out[i].On = &anyOn
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// GetGroup handles GET /groups/{gid}: the group with the current state of each plug.
func (h Plugs) GetGroup(w http.ResponseWriter, r *http.Request) {
	g, ok := h.group(w, r)
	if !ok {
		return
	}
	members, err := h.members(r.Context(), g)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{"id": g.ID, "name": g.Name, "icon": g.Icon, "icon_color": g.IconColor,
		"alexa_name": g.AlexaName, "plugs": h.Control.Statuses(ctx, members)})
}

// CreateGroup handles POST /groups
// {"name":"Kontor","icon":"🖥️","icon_color":"#f59e0b","alexa_name":"office","plugs":[1,2]}.
func (h Plugs) CreateGroup(w http.ResponseWriter, r *http.Request) {
	var req groupRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Name == nil {
		writeError(w, http.StatusBadRequest, errors.New("name krävs"))
		return
	}
	name, ok := validName(w, *req.Name)
	if !ok {
		return
	}
	icon, ok := validIcon(w, req.Icon)
	if !ok {
		return
	}
	color, ok := validColor(w, req.IconColor)
	if !ok {
		return
	}
	alexaName, ok := validAlexaName(w, req.AlexaName)
	if !ok {
		return
	}
	ids, ok := h.resolvePlugs(w, r, req.Plugs)
	if !ok {
		return
	}
	id, err := h.Store.CreateGroup(r.Context(), name, icon, color, alexaName, ids)
	if errors.Is(err, store.ErrDuplicate) {
		writeError(w, http.StatusConflict, errDuplicateGroup)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeGroup(w, r, strconv.Itoa(id), http.StatusCreated)
}

// UpdateGroup handles PATCH /groups/{gid} {"name":"...","icon":"...","alexa_name":"...","plugs":[...]} –
// plugs replaces the members, "" removes icon, icon_color or alexa_name.
func (h Plugs) UpdateGroup(w http.ResponseWriter, r *http.Request) {
	g, ok := h.group(w, r)
	if !ok {
		return
	}
	var req groupRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Name != nil {
		name, ok := validName(w, *req.Name)
		if !ok {
			return
		}
		req.Name = &name
	}
	if req.Icon, ok = validIcon(w, req.Icon); !ok {
		return
	}
	if req.IconColor, ok = validColor(w, req.IconColor); !ok {
		return
	}
	if req.AlexaName, ok = validAlexaName(w, req.AlexaName); !ok {
		return
	}
	var ids []int
	if req.Plugs != nil {
		if ids, ok = h.resolvePlugs(w, r, req.Plugs); !ok {
			return
		}
	}
	err := h.Store.UpdateGroup(r.Context(), g.ID, store.GroupUpdate{
		Name: req.Name, Icon: req.Icon, IconColor: req.IconColor, AlexaName: req.AlexaName, PlugIDs: ids,
	})
	if errors.Is(err, store.ErrDuplicate) {
		writeError(w, http.StatusConflict, errDuplicateGroup)
		return
	}
	if err != nil {
		writeStoreError(w, err, "gruppen")
		return
	}
	h.writeGroup(w, r, strconv.Itoa(g.ID), http.StatusOK)
}

// DeleteGroup handles DELETE /groups/{gid}. The plugs themselves are not affected.
func (h Plugs) DeleteGroup(w http.ResponseWriter, r *http.Request) {
	g, ok := h.group(w, r)
	if !ok {
		return
	}
	if err := h.Store.DeleteGroup(r.Context(), g.ID); err != nil {
		writeStoreError(w, err, "gruppen")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GroupOn, GroupOff and GroupToggle handle POST /groups/{gid}/on|off|toggle.
func (h Plugs) GroupOn(w http.ResponseWriter, r *http.Request)  { h.groupAction(w, r, plugs.ActionOn) }
func (h Plugs) GroupOff(w http.ResponseWriter, r *http.Request) { h.groupAction(w, r, plugs.ActionOff) }
func (h Plugs) GroupToggle(w http.ResponseWriter, r *http.Request) {
	h.groupAction(w, r, plugs.ActionToggle)
}

func (h Plugs) groupAction(w http.ResponseWriter, r *http.Request, a plugs.Action) {
	g, ok := h.group(w, r)
	if !ok {
		return
	}
	members, err := h.members(r.Context(), g)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if len(members) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("gruppen har inga uttag"))
		return
	}
	o := control.Origin{Source: control.SourceAPI, GroupID: &g.ID}
	if c, ok := auth.ClientFromContext(r.Context()); ok {
		o.Client = &c
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	results := h.Control.RunGroup(ctx, members, a, o)

	okCount := 0
	for _, res := range results {
		if res.OK {
			okCount++
		}
	}
	status := http.StatusOK
	if okCount == 0 {
		status = http.StatusBadGateway // nothing worked
	}
	writeJSON(w, status, map[string]any{
		"id": g.ID, "name": g.Name, "action": a,
		"ok": okCount, "failed": len(results) - okCount, "plugs": results,
	})
}

// GroupHistory handles GET /groups/{gid}/history?limit=50.
func (h Plugs) GroupHistory(w http.ResponseWriter, r *http.Request) {
	g, ok := h.group(w, r)
	if !ok {
		return
	}
	limit, ok := intParam(w, r, "limit", 50, 1, 500)
	if !ok {
		return
	}
	events, err := h.Store.ListGroupEvents(r.Context(), g.ID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for i := range events {
		events[i].CreatedAt = events[i].CreatedAt.In(h.loc())
	}
	writeJSON(w, http.StatusOK, events)
}

// ---------- helpers ----------

func (h Plugs) group(w http.ResponseWriter, r *http.Request) (store.Group, bool) {
	g, err := h.Store.GetGroup(r.Context(), r.PathValue("gid"))
	if err != nil {
		writeStoreError(w, err, "gruppen")
		return g, false
	}
	return g, true
}

func (h Plugs) writeGroup(w http.ResponseWriter, r *http.Request, idOrName string, status int) {
	g, err := h.Store.GetGroup(r.Context(), idOrName)
	if err != nil {
		writeStoreError(w, err, "gruppen")
		return
	}
	names, err := h.plugNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, status, toGroupResponse(g, names))
}

func toGroupResponse(g store.Group, names map[int]string) groupResponse {
	resp := groupResponse{ID: g.ID, Name: g.Name, Icon: g.Icon, IconColor: g.IconColor, AlexaName: g.AlexaName, Plugs: []groupPlug{}}
	for _, id := range g.PlugIDs {
		resp.Plugs = append(resp.Plugs, groupPlug{ID: id, Name: names[id]})
	}
	return resp
}

// members returns the group's plugs; Plug is nil for plugs that couldn't be loaded.
func (h Plugs) members(ctx context.Context, g store.Group) ([]control.Member, error) {
	return control.GroupMembers(ctx, h.Store, h.Registry, g)
}

func (h Plugs) plugNames(ctx context.Context) (map[int]string, error) {
	all, err := h.Store.ListPlugs(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(all))
	for _, p := range all {
		names[p.ID] = p.Name
	}
	return names, nil
}

// resolvePlugs turns [1, "Kontor - Fönster"] into plug ids, using the database so that
// plugs without an IP yet can be added too.
func (h Plugs) resolvePlugs(w http.ResponseWriter, r *http.Request, refs []any) ([]int, bool) {
	all, err := h.Store.ListPlugs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return nil, false
	}
	ids := []int{}
	var unknown []string
	for _, ref := range refs {
		var key string
		switch v := ref.(type) {
		case float64:
			key = strconv.Itoa(int(v))
		case string:
			key = v
		default:
			unknown = append(unknown, fmt.Sprint(ref))
			continue
		}
		found := false
		for _, p := range all {
			if strconv.Itoa(p.ID) == key || p.Name == key {
				ids = append(ids, p.ID)
				found = true
				break
			}
		}
		if !found {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("okända uttag: %s", strings.Join(unknown, ", ")))
		return nil, false
	}
	return ids, true
}

func validName(w http.ResponseWriter, s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 100 {
		writeError(w, http.StatusBadRequest, errors.New("name måste vara 1–100 tecken"))
		return "", false
	}
	return s, true
}
