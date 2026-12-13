package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/jobs"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/plugsync"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/sun"
	"github.com/jonas/go_api/internal/tuya"
)

// Plugs serves /plugs, /schedules and /timers.
type Plugs struct {
	Registry     *plugs.Registry
	Control      *control.Controller
	Store        *store.Store
	Reload       func(context.Context) error // re-reads plugs from the database
	Sync         func(context.Context) (plugsync.Report, error)
	SyncLights   func(context.Context) (jobs.LightReport, error) // nil = no GOVEE_API_KEY
	Loc          *time.Location
	PollInterval time.Duration
	Place        *sun.Location // for sunrise/sunset schedules; nil if LATITUDE/LONGITUDE aren't set
}

// offlineWait is how long lists wait for a plug that is already known to be offline: one
// short attempt instead of the retries, so a list doesn't take 8 s every time.
const offlineWait = 3 * time.Second

// quickStatus reads a plug for a list.
func quickStatus(ctx context.Context, p *plugs.Plug) (plugs.Status, error) {
	if p.OfflineSince() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, offlineWait)
		defer cancel()
	}
	return p.Status(ctx)
}

// offlineText is the error shown in lists for a plug that didn't answer.
func offlineText(p *plugs.Plug) string {
	if p.OfflineInApp() {
		return "offline även i Tuya-appen – kontrollera ström och Wi-Fi"
	}
	return "svarar inte"
}

// inLoc returns t in loc, or nil.
func inLoc(t *time.Time, loc *time.Location) *time.Time {
	if t == nil {
		return nil
	}
	v := t.In(loc)
	return &v
}

func (h Plugs) loc() *time.Location {
	if h.Loc != nil {
		return h.Loc
	}
	return time.Local
}

// ---------- plugs ----------

// plugListItem is one plug in GET /plugs, with its current state.
type plugListItem struct {
	*plugs.Plug
	Online       bool       `json:"online"`
	OfflineSince *time.Time `json:"offline_since"`            // when it stopped answering; null while online
	OfflineInApp bool       `json:"offline_in_app,omitempty"` // the Tuya app says it's offline too (no power/Wi-Fi)
	On           *bool      `json:"on"`                       // null if the plug didn't answer
	PowerW       *float64   `json:"power_w,omitempty"`
	Error        string     `json:"error,omitempty"`
}

// List handles GET /plugs. All plugs are asked for their state in parallel.
func (h Plugs) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	list := h.Registry.List()
	out := make([]plugListItem, len(list))
	var wg sync.WaitGroup
	for i, p := range list {
		out[i].Plug = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := quickStatus(ctx, p)
			if err != nil {
				out[i].Error = offlineText(p)
				return
			}
			out[i].On, out[i].PowerW = &st.On, st.PowerW
		}()
	}
	wg.Wait()
	for i, p := range list {
		out[i].OfflineSince = inLoc(p.OfflineSince(), h.loc())
		out[i].OfflineInApp = out[i].Error != "" && p.OfflineInApp()
		out[i].Online = out[i].OfflineSince == nil && out[i].Error == ""
	}
	writeJSON(w, http.StatusOK, out)
}

// Get handles GET /plugs/{id}.
func (h Plugs) Get(w http.ResponseWriter, r *http.Request) {
	p, ok := h.plug(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	status, err := p.Status(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err) // the API works; the device behind it didn't
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// On, Off and Toggle handle POST /plugs/{id}/on|off|toggle.
func (h Plugs) On(w http.ResponseWriter, r *http.Request)     { h.action(w, r, plugs.ActionOn) }
func (h Plugs) Off(w http.ResponseWriter, r *http.Request)    { h.action(w, r, plugs.ActionOff) }
func (h Plugs) Toggle(w http.ResponseWriter, r *http.Request) { h.action(w, r, plugs.ActionToggle) }

func (h Plugs) action(w http.ResponseWriter, r *http.Request, a plugs.Action) {
	p, ok := h.plug(w, r)
	if !ok {
		return
	}
	var client *auth.Client
	if c, ok := auth.ClientFromContext(r.Context()); ok {
		client = &c
	}
	// Long enough for the plug's retries (a Wi-Fi plug that is waking up), within WriteTimeout.
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	status, err := h.Control.Run(ctx, p, a, control.Origin{Source: control.SourceAPI, Client: client})
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

// Update handles PATCH /plugs/{id} {"name": "...", "ip": "...", "version": "3.4"}.
// It looks the plug up in the database, not the registry, so a plug that couldn't be loaded
// (e.g. no IP yet after setup) can be fixed through the API.
func (h Plugs) Update(w http.ResponseWriter, r *http.Request) {
	all, err := h.Store.ListPlugs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var dbPlug *store.Plug
	for i := range all {
		if strconv.Itoa(all[i].ID) == r.PathValue("id") || all[i].Name == r.PathValue("id") {
			dbPlug = &all[i]
		}
	}
	if dbPlug == nil {
		writeError(w, http.StatusNotFound, plugs.ErrNotFound)
		return
	}
	var u store.PlugUpdate
	if !decode(w, r, &u) {
		return
	}
	if u.Name != nil {
		n := strings.TrimSpace(*u.Name)
		if n == "" || len(n) > 100 {
			writeError(w, http.StatusBadRequest, errors.New("name måste vara 1–100 tecken"))
			return
		}
		u.Name = &n
	}
	if u.Version != nil && !contains(tuya.SupportedVersions, *u.Version) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("version måste vara en av %v", tuya.SupportedVersions))
		return
	}
	err = h.Store.UpdatePlug(r.Context(), dbPlug.ID, u)
	if errors.Is(err, store.ErrDuplicate) {
		writeError(w, http.StatusConflict, errors.New("det finns redan ett uttag med det namnet"))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err := h.Reload(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	updated, err := h.Registry.ByID(dbPlug.ID)
	if err != nil {
		// Saved, but still not usable – e.g. the IP is set but the version is wrong.
		writeJSON(w, http.StatusOK, map[string]any{
			"id": dbPlug.ID, "saved": true,
			"warning": "uttaget sparades men kan inte användas än – kontrollera ip och version, eller kör npm run setup",
		})
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// ---------- history & stats ----------

// History handles GET /plugs/{id}/history?limit=50.
func (h Plugs) History(w http.ResponseWriter, r *http.Request) {
	p, ok := h.plug(w, r)
	if !ok {
		return
	}
	limit, ok := intParam(w, r, "limit", 50, 1, 500)
	if !ok {
		return
	}
	events, err := h.Store.ListEvents(r.Context(), p.Num, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for i := range events {
		events[i].CreatedAt = events[i].CreatedAt.In(h.loc())
	}
	writeJSON(w, http.StatusOK, events)
}

// StatusHistory handles GET /plugs/{id}/status-history?hours=24.
func (h Plugs) StatusHistory(w http.ResponseWriter, r *http.Request) {
	p, ok := h.plug(w, r)
	if !ok {
		return
	}
	hours, ok := intParam(w, r, "hours", 24, 1, 24*31)
	if !ok {
		return
	}
	samples, err := h.Store.ListStatus(r.Context(), p.Num, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for i := range samples {
		samples[i].CreatedAt = samples[i].CreatedAt.In(h.loc())
	}
	writeJSON(w, http.StatusOK, samples)
}

// Stats handles GET /plugs/{id}/stats?days=7: minutes on and online per day.
func (h Plugs) Stats(w http.ResponseWriter, r *http.Request) {
	p, ok := h.plug(w, r)
	if !ok {
		return
	}
	days, ok := intParam(w, r, "days", 7, 1, 90)
	if !ok {
		return
	}
	now := time.Now().In(h.loc())
	from := time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, h.loc())
	samples, err := h.Store.ListStatus(r.Context(), p.Num, from)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	maxGap := 2 * h.PollInterval
	if maxGap <= 0 {
		maxGap = 2 * time.Minute
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plug_id": p.Num,
		"days":    jobs.DailyStats(samples, from, now, h.loc(), maxGap),
	})
}

// ---------- schedules ----------
//
// Schedules and timers belong to a plug (/plugs/{id}/...) or a group (/groups/{gid}/...).

// scheduleRequest: either "time" ("07:00") or "sun" ("sunset"/"sunrise") with an optional
// "offset_minutes" (-30 = 30 minutes before).
type scheduleRequest struct {
	Action        string   `json:"action"`
	Time          string   `json:"time"`
	Sun           string   `json:"sun"`
	OffsetMinutes *int     `json:"offset_minutes"`
	Days          []string `json:"days"`
	Enabled       *bool    `json:"enabled"`
}

// Schedules handles GET /plugs/{id}/schedules.
func (h Plugs) Schedules(w http.ResponseWriter, r *http.Request) {
	if p, ok := h.plug(w, r); ok {
		h.listSchedules(w, r, store.Target{PlugID: p.Num})
	}
}

// GroupSchedules handles GET /groups/{gid}/schedules.
func (h Plugs) GroupSchedules(w http.ResponseWriter, r *http.Request) {
	if g, ok := h.group(w, r); ok {
		h.listSchedules(w, r, store.Target{GroupID: g.ID})
	}
}

// CreateSchedule handles POST /plugs/{id}/schedules {"action":"on","time":"07:00","days":["weekdays"]}.
func (h Plugs) CreateSchedule(w http.ResponseWriter, r *http.Request) {
	if p, ok := h.plug(w, r); ok {
		h.createSchedule(w, r, store.Target{PlugID: p.Num})
	}
}

// CreateGroupSchedule handles POST /groups/{gid}/schedules.
func (h Plugs) CreateGroupSchedule(w http.ResponseWriter, r *http.Request) {
	if g, ok := h.group(w, r); ok {
		h.createSchedule(w, r, store.Target{GroupID: g.ID})
	}
}

func (h Plugs) listSchedules(w http.ResponseWriter, r *http.Request, t store.Target) {
	list, err := h.Store.ListSchedules(r.Context(), t)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for i := range list {
		h.decorate(&list[i])
	}
	writeJSON(w, http.StatusOK, list)
}

func (h Plugs) createSchedule(w http.ResponseWriter, r *http.Request, t store.Target) {
	var req scheduleRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := plugs.ParseAction(req.Action)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	mask, err := jobs.ParseDays(req.Days)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	sch := store.Schedule{Action: string(a), Weekdays: mask, Enabled: req.Enabled == nil || *req.Enabled}

	switch {
	case req.Time != "" && req.Sun == "":
		if req.OffsetMinutes != nil {
			writeError(w, http.StatusBadRequest, errors.New("offset_minutes används bara med sun"))
			return
		}
		tod, err := jobs.ParseTimeOfDay(req.Time)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		sch.TimeOfDay = &tod
	case req.Sun != "" && req.Time == "":
		if h.Place == nil {
			writeError(w, http.StatusBadRequest, errors.New("scheman efter solen kräver LATITUDE och LONGITUDE i .env"))
			return
		}
		e, err := sun.ParseEvent(req.Sun)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		ev := string(e)
		sch.SunEvent = &ev
		if req.OffsetMinutes != nil {
			if *req.OffsetMinutes < -jobs.MaxOffset || *req.OffsetMinutes > jobs.MaxOffset {
				writeError(w, http.StatusBadRequest, fmt.Errorf("offset_minutes måste vara mellan -%d och %d", jobs.MaxOffset, jobs.MaxOffset))
				return
			}
			sch.Offset = *req.OffsetMinutes
		}
	default:
		writeError(w, http.StatusBadRequest, errors.New(`ange antingen "time" (t.ex. "07:00") eller "sun" ("sunrise"/"sunset")`))
		return
	}

	// A time that already passed today starts tomorrow instead of firing right away.
	if now := time.Now().In(h.loc()); jobs.AlreadyPassedToday(sch, now, h.Place) {
		today := now.Format("2006-01-02")
		sch.LastRunDate = &today
	}
	id, err := h.Store.CreateSchedule(r.Context(), t, sch)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	h.writeSchedule(w, r, id, http.StatusCreated)
}

// UpdateSchedule handles PATCH /schedules/{sid} {"enabled": false}.
func (h Plugs) UpdateSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "sid")
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, errors.New("enabled krävs"))
		return
	}
	if err := h.Store.SetScheduleEnabled(r.Context(), id, *req.Enabled); err != nil {
		writeStoreError(w, err, "schemat")
		return
	}
	h.writeSchedule(w, r, id, http.StatusOK)
}

// DeleteSchedule handles DELETE /schedules/{sid}.
func (h Plugs) DeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "sid")
	if !ok {
		return
	}
	if err := h.Store.DeleteSchedule(r.Context(), id); err != nil {
		writeStoreError(w, err, "schemat")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h Plugs) writeSchedule(w http.ResponseWriter, r *http.Request, id, status int) {
	sch, err := h.Store.GetSchedule(r.Context(), id)
	if err != nil {
		writeStoreError(w, err, "schemat")
		return
	}
	h.decorate(&sch)
	writeJSON(w, status, sch)
}

// decorate fills the computed fields: day names and the next run time.
func (h Plugs) decorate(s *store.Schedule) {
	s.Days = jobs.FormatDays(s.Weekdays)
	s.NextRun = jobs.NextRun(*s, time.Now().In(h.loc()), h.Place)
}

// ---------- timers ----------

type timerRequest struct {
	Action    string `json:"action"`
	InMinutes *int   `json:"in_minutes"`
	At        string `json:"at"` // "2026-12-11T07:00" (local) or RFC 3339
}

// Timers handles GET /plugs/{id}/timers (pending only).
func (h Plugs) Timers(w http.ResponseWriter, r *http.Request) {
	if p, ok := h.plug(w, r); ok {
		h.listTimers(w, r, store.Target{PlugID: p.Num})
	}
}

// GroupTimers handles GET /groups/{gid}/timers (pending only).
func (h Plugs) GroupTimers(w http.ResponseWriter, r *http.Request) {
	if g, ok := h.group(w, r); ok {
		h.listTimers(w, r, store.Target{GroupID: g.ID})
	}
}

// CreateTimer handles POST /plugs/{id}/timers {"action":"off","in_minutes":120}.
func (h Plugs) CreateTimer(w http.ResponseWriter, r *http.Request) {
	if p, ok := h.plug(w, r); ok {
		h.createTimer(w, r, store.Target{PlugID: p.Num})
	}
}

// CreateGroupTimer handles POST /groups/{gid}/timers.
func (h Plugs) CreateGroupTimer(w http.ResponseWriter, r *http.Request) {
	if g, ok := h.group(w, r); ok {
		h.createTimer(w, r, store.Target{GroupID: g.ID})
	}
}

func (h Plugs) listTimers(w http.ResponseWriter, r *http.Request, t store.Target) {
	list, err := h.Store.ListTimers(r.Context(), t, true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for i := range list {
		list[i].RunAt = list[i].RunAt.In(h.loc())
	}
	writeJSON(w, http.StatusOK, list)
}

func (h Plugs) createTimer(w http.ResponseWriter, r *http.Request, t store.Target) {
	var req timerRequest
	if !decode(w, r, &req) {
		return
	}
	a, err := plugs.ParseAction(req.Action)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var runAt time.Time
	switch {
	case req.InMinutes != nil && req.At == "":
		if *req.InMinutes < 1 || *req.InMinutes > 60*24*31 {
			writeError(w, http.StatusBadRequest, errors.New("in_minutes måste vara 1–44640"))
			return
		}
		runAt = time.Now().Add(time.Duration(*req.InMinutes) * time.Minute)
	case req.At != "" && req.InMinutes == nil:
		if runAt, err = parseLocalTime(req.At, h.loc()); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if runAt.Before(time.Now()) {
			writeError(w, http.StatusBadRequest, errors.New("at har redan passerat"))
			return
		}
	default:
		writeError(w, http.StatusBadRequest, errors.New("ange antingen in_minutes eller at"))
		return
	}
	id, err := h.Store.CreateTimer(r.Context(), t, runAt, string(a))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := store.Timer{ID: id, Action: string(a), RunAt: runAt.In(h.loc()).Truncate(time.Millisecond)}
	if t.PlugID > 0 {
		out.PlugID = &t.PlugID
	} else {
		out.GroupID = &t.GroupID
	}
	writeJSON(w, http.StatusCreated, out)
}

// DeleteTimer handles DELETE /timers/{tid}.
func (h Plugs) DeleteTimer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "tid")
	if !ok {
		return
	}
	if err := h.Store.DeleteTimer(r.Context(), id); err != nil {
		writeStoreError(w, err, "timern")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SyncNow handles POST /plugs/sync: fetch plugs from the Tuya account right away instead of
// waiting for the background sync (new plugs from the app, moved plugs).
func (h Plugs) SyncNow(w http.ResponseWriter, r *http.Request) {
	if h.Sync == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("synk mot Tuya är inte konfigurerad"))
		return
	}
	// Scanning the network can take longer than the server's normal write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	rep, err := h.Sync(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// ---------- helpers ----------

func (h Plugs) plug(w http.ResponseWriter, r *http.Request) (*plugs.Plug, bool) {
	p, err := h.Registry.Get(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return nil, false
	}
	return p, true
}

func parseLocalTime(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("ogiltig tid %q, använd t.ex. 2026-12-11T07:00", s)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("ogiltig JSON: %v", err))
		return false
	}
	return true
}

func intParam(w http.ResponseWriter, r *http.Request, name string, def, min, max int) (int, bool) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		writeError(w, http.StatusBadRequest, fmt.Errorf("%s måste vara ett heltal %d–%d", name, min, max))
		return 0, false
	}
	return n, true
}

func pathInt(w http.ResponseWriter, r *http.Request, name string) (int, bool) {
	n, err := strconv.Atoi(r.PathValue(name))
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("hittades inte"))
		return 0, false
	}
	return n, true
}

func writeStoreError(w http.ResponseWriter, err error, what string) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Errorf("%s finns inte", what))
		return
	}
	writeError(w, http.StatusInternalServerError, err)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
