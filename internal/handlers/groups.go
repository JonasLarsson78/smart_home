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
	ID           int        `json:"id"`
	Name         string     `json:"name"`
	On           *bool      `json:"on,omitempty"`
	Error        string     `json:"error,omitempty"`
	OfflineSince *time.Time `json:"offline_since,omitempty"` // GET /groups: when it stopped answering
}

type groupResponse struct {
	ID        int          `json:"id"`
	Name      string       `json:"name"`
	Icon      *string      `json:"icon"`
	IconColor *string      `json:"icon_color"`
	AlexaName *string      `json:"alexa_name"`
	On        *bool        `json:"on,omitempty"` // GET /groups: true if any plug is on
	Plugs     []groupPlug  `json:"plugs"`
	IR        []groupIR    `json:"ir"`
	Lights    []groupLight `json:"lights"`
}

// groupLight is a light in a group with what is set when the group is switched on (null =
// the light keeps its own setting). On and Error are only in GET /groups/{gid}.
type groupLight struct {
	ID         int     `json:"id"`
	Name       string  `json:"name"`
	Brightness *int    `json:"brightness"`
	Color      *string `json:"color"`
	Kelvin     *int    `json:"kelvin"`
	On         *bool   `json:"on,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// groupIR is an IR device in a group with the keys pressed, in order, when the group is
// switched on/off.
type groupIR struct {
	ID   int      `json:"id"`
	Name string   `json:"name"`
	On   []string `json:"on"`
	Off  []string `json:"off"`
}

// groupRequest: plugs may be given as numbers (1) or names ("Kontor - Fönster").
// icon is an emoji or an icon name for the app ("" removes it in PATCH).
type groupRequest struct {
	Name      *string `json:"name"`
	Icon      *string `json:"icon"`
	IconColor *string `json:"icon_color"` // "#f59e0b" or "#fa0"; "" removes it in PATCH
	AlexaName *string `json:"alexa_name"` // English name Alexa recognises, e.g. "office"; "" removes it in PATCH
	Plugs     []any   `json:"plugs"`
	// IR devices: 1, "TV" (power on and off) or {"id":"TV Box","on":["menu"],"off":[]}.
	IR []any `json:"ir"`
	// Lights: 1, "TV Backlight" or {"id":"TV Backlight","brightness":40,"color":"#ff8800"}.
	Lights []any `json:"lights"`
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
	irNames, err := h.irNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	lightNames, err := h.lightNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// Ask every plug that is in some group once, all at the same time.
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	type state struct {
		on    *bool
		err   string
		since *time.Time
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
			s, err := quickStatus(ctx, p)
			if err != nil {
				st.err = offlineText(p)
				st.since = inLoc(p.OfflineSince(), h.loc())
				return
			}
			st.on = &s.On
		}()
	}
	wg.Wait()

	out := make([]groupResponse, len(groups))
	for i, g := range groups {
		out[i] = toGroupResponse(g, names, irNames, lightNames)
		for j := range out[i].Plugs {
			gp := &out[i].Plugs[j]
			st := states[gp.ID]
			gp.On, gp.Error, gp.OfflineSince = st.on, st.err, st.since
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
	statuses := h.Control.Statuses(ctx, members)
	plugRes, _, _ := splitResults(statuses)
	writeJSON(w, http.StatusOK, map[string]any{"id": g.ID, "name": g.Name, "icon": g.Icon, "icon_color": g.IconColor,
		"alexa_name": g.AlexaName, "plugs": plugRes, "ir": irMembers(members), "lights": lightMembers(members, statuses)})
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
	irs, ok := h.resolveIR(w, r, req.IR)
	if !ok {
		return
	}
	lights, ok := h.resolveLights(w, r, req.Lights)
	if !ok {
		return
	}
	id, err := h.Store.CreateGroup(r.Context(), store.NewGroup{
		Name: name, Icon: icon, IconColor: color, AlexaName: alexaName, PlugIDs: ids, IR: irs, Lights: lights,
	})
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
	var irs []store.GroupIR
	if req.IR != nil {
		if irs, ok = h.resolveIR(w, r, req.IR); !ok {
			return
		}
	}
	var lights []store.GroupLight
	if req.Lights != nil {
		if lights, ok = h.resolveLights(w, r, req.Lights); !ok {
			return
		}
	}
	err := h.Store.UpdateGroup(r.Context(), g.ID, store.GroupUpdate{
		Name: req.Name, Icon: req.Icon, IconColor: req.IconColor, AlexaName: req.AlexaName, PlugIDs: ids, IR: irs,
		Lights: lights,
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
		writeError(w, http.StatusBadRequest, errors.New("gruppen har inga uttag, IR-apparater eller lampor"))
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
	plugRes, irRes, lightRes := splitResults(results)
	writeJSON(w, status, map[string]any{
		"id": g.ID, "name": g.Name, "action": a,
		"ok": okCount, "failed": len(results) - okCount, "plugs": plugRes, "ir": irRes, "lights": lightRes,
	})
}

// splitResults separates plug, IR and light results; all are non-nil.
func splitResults(all []control.Result) (plugRes, irRes, lightRes []control.Result) {
	plugRes, irRes, lightRes = []control.Result{}, []control.Result{}, []control.Result{}
	for _, res := range all {
		switch {
		case res.IR:
			irRes = append(irRes, res)
		case res.Light:
			lightRes = append(lightRes, res)
		default:
			plugRes = append(plugRes, res)
		}
	}
	return plugRes, irRes, lightRes
}

// lightMembers lists the group's lights with their settings and, from statuses (same order
// as members), whether they are on.
func lightMembers(members []control.Member, statuses []control.Result) []groupLight {
	out := []groupLight{}
	for i, m := range members {
		if !m.IsLight() {
			continue
		}
		gl := groupLight{ID: m.ID, Name: m.Name, Brightness: m.LightOn.Brightness, Color: m.LightOn.Color, Kelvin: m.LightOn.Kelvin}
		if i < len(statuses) {
			gl.On, gl.Error = statuses[i].On, statuses[i].Error
		}
		out = append(out, gl)
	}
	return out
}

// irMembers lists the group's IR devices with their keys.
func irMembers(members []control.Member) []groupIR {
	out := []groupIR{}
	for _, m := range members {
		if m.IsIR() {
			out = append(out, groupIR{ID: m.ID, Name: m.Name, On: m.IROn, Off: m.IROff})
		}
	}
	return out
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
	irNames, err := h.irNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	lightNames, err := h.lightNames(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, status, toGroupResponse(g, names, irNames, lightNames))
}

func toGroupResponse(g store.Group, names, irNames, lightNames map[int]string) groupResponse {
	resp := groupResponse{ID: g.ID, Name: g.Name, Icon: g.Icon, IconColor: g.IconColor, AlexaName: g.AlexaName,
		Plugs: []groupPlug{}, IR: []groupIR{}, Lights: []groupLight{}}
	for _, id := range g.PlugIDs {
		resp.Plugs = append(resp.Plugs, groupPlug{ID: id, Name: names[id]})
	}
	for _, m := range g.IR {
		resp.IR = append(resp.IR, groupIR{ID: m.ID, Name: irNames[m.ID], On: m.On, Off: m.Off})
	}
	for _, m := range g.Lights {
		resp.Lights = append(resp.Lights, groupLight{ID: m.ID, Name: lightNames[m.ID], Brightness: m.Brightness, Color: m.Color, Kelvin: m.Kelvin})
	}
	return resp
}

func (h Plugs) lightNames(ctx context.Context) (map[int]string, error) {
	all, err := h.Store.ListLights(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(all))
	for _, x := range all {
		names[x.ID] = x.Name
	}
	return names, nil
}

// resolveLights turns [1, "TV Backlight", {"id":"TV Backlight","brightness":40,"color":"#ff8800"}]
// into group lights. brightness, color and kelvin are set when the group is switched on.
func (h Plugs) resolveLights(w http.ResponseWriter, r *http.Request, refs []any) ([]store.GroupLight, bool) {
	all, err := h.Store.ListLights(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return nil, false
	}
	out := []store.GroupLight{}
	for _, ref := range refs {
		m, err := parseGroupLight(ref, all)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return nil, false
		}
		out = append(out, m)
	}
	return out, true
}

// parseGroupLight reads one entry of "lights" in a group request.
func parseGroupLight(ref any, all []store.Light) (store.GroupLight, error) {
	var m store.GroupLight
	idRef := ref
	if obj, isObj := ref.(map[string]any); isObj {
		idRef = obj["id"]
		var set control.LightSettings
		for field, dst := range map[string]**int{"brightness": &set.Brightness, "kelvin": &set.Kelvin} {
			switch v := obj[field].(type) {
			case nil:
			case float64:
				n := int(v)
				*dst = &n
			default:
				return m, fmt.Errorf("lampa %v: %s ska vara ett tal", idRef, field)
			}
		}
		switch v := obj["color"].(type) {
		case nil:
		case string:
			set.Color = &v
		default:
			return m, fmt.Errorf(`lampa %v: color ska vara en hexfärg, t.ex. "#ff8800"`, idRef)
		}
		if err := validLightSettings(&set); err != nil {
			return m, fmt.Errorf("lampa %v: %v", idRef, err)
		}
		m.Brightness, m.Color, m.Kelvin = set.Brightness, set.Color, set.Kelvin
	}
	var key string
	switch v := idRef.(type) {
	case float64:
		key = strconv.Itoa(int(v))
	case string:
		key = v
	}
	for _, x := range all {
		if key != "" && (strconv.Itoa(x.ID) == key || x.Name == key) {
			m.ID = x.ID
			return m, nil
		}
	}
	return m, fmt.Errorf("okänd lampa: %v", idRef)
}

func (h Plugs) irNames(ctx context.Context) (map[int]string, error) {
	all, err := h.Store.ListIRDevices(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(all))
	for _, x := range all {
		names[x.ID] = x.Name
	}
	return names, nil
}

// maxIRKeys caps the keys per device and action (they fit the 255-character column).
const maxIRKeys = 10

// irKeys reads the keys for one action: "menu", ["menu","ok"], "none" or [] (nothing). Keys are
// "power" or a key name such as "menu": lower case, at most 20 characters, no commas.
func irKeys(v any) ([]string, error) {
	var raw []any
	switch x := v.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(x), "none") {
			return []string{}, nil
		}
		raw = []any{x}
	case []any:
		raw = x
	default:
		return nil, errors.New(`ska vara en knapp ("power", "menu" ...), en lista med knappar eller "none"`)
	}
	if len(raw) > maxIRKeys {
		return nil, fmt.Errorf("högst %d knappar", maxIRKeys)
	}
	keys := []string{}
	for _, r := range raw {
		str, ok := r.(string)
		k := strings.ToLower(strings.TrimSpace(str))
		if !ok || k == "" || utf8.RuneCountInString(k) > 20 || strings.ContainsRune(k, ',') ||
			strings.IndexFunc(k, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("ogiltig knapp %v", r)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// resolveIR turns [1, "TV", {"id":"TV Box","on":["menu"],"off":"none"}] into IR members; a
// plain id or name, or a missing "on"/"off", means power.
func (h Plugs) resolveIR(w http.ResponseWriter, r *http.Request, refs []any) ([]store.GroupIR, bool) {
	all, err := h.Store.ListIRDevices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return nil, false
	}
	find := func(ref any) (int, bool) {
		var key string
		switch v := ref.(type) {
		case float64:
			key = strconv.Itoa(int(v))
		case string:
			key = v
		default:
			return 0, false
		}
		for _, x := range all {
			if strconv.Itoa(x.ID) == key || x.Name == key {
				return x.ID, true
			}
		}
		return 0, false
	}
	out := []store.GroupIR{}
	for _, ref := range refs {
		m := store.GroupIR{On: []string{control.KeyPower}, Off: []string{control.KeyPower}}
		idRef := ref
		if obj, isObj := ref.(map[string]any); isObj {
			idRef = obj["id"]
			for field, dst := range map[string]*[]string{"on": &m.On, "off": &m.Off} {
				v, present := obj[field]
				if !present {
					continue
				}
				keys, err := irKeys(v)
				if err != nil {
					writeError(w, http.StatusBadRequest, fmt.Errorf("IR-apparat %v, %s: %v", idRef, field, err))
					return nil, false
				}
				*dst = keys
			}
		}
		id, ok := find(idRef)
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Errorf("okänd IR-apparat: %v", idRef))
			return nil, false
		}
		m.ID = id
		out = append(out, m)
	}
	return out, true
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
