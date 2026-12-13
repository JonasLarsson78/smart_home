package jobs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/plugsync"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/sun"
)

type Runner struct {
	Store      *store.Store
	Registry   *plugs.Registry
	Controller *control.Controller
	Log        *log.Logger
	Loc        *time.Location
	Place      *sun.Location // for sunrise/sunset schedules; nil if not configured

	PollInterval  time.Duration // 0 disables status polling
	Retention     time.Duration // how long status samples are kept
	ReloadEvery   time.Duration
	OnPlugsLoaded func(errs []error) // called after each reload (for logging)

	// Sync keeps the plugs in step with the Tuya account (nil = off).
	Syncer    *plugsync.Syncer
	SyncEvery time.Duration

	// Sensors are read from the Tuya cloud every SensorEvery (nil = off).
	Sensors     *SensorPoller
	SensorEvery time.Duration

	// Lights are synced from the Govee account every LightSyncEvery (nil = off).
	Lights         *LightSync
	LightSyncEvery time.Duration

	sunLoggedFor string // date the sun times were last logged for
	lastSyncLog  string // what the last sync warned about, so it's logged only when it changes
	syncMu       sync.Mutex
}

// ReloadPlugs reads the plugs from the database into the registry.
func (r *Runner) ReloadPlugs(ctx context.Context) error {
	list, err := r.Store.ListPlugs(ctx)
	if err != nil {
		return err
	}
	cfgs := make([]plugs.Config, len(list))
	for i, p := range list {
		cfgs[i] = plugs.Config{ID: p.ID, Name: p.Name, DeviceID: p.DeviceID, Key: p.LocalKey, IP: p.IP, Version: p.Version}
	}
	errs := r.Registry.Set(cfgs)
	if r.OnPlugsLoaded != nil {
		r.OnPlugsLoaded(errs)
	}
	return nil
}

// SyncNow fetches the plugs from the Tuya account, adds new ones, follows plugs that moved,
// and reloads. New and changed plugs are always logged; problems only when they change.
func (r *Runner) SyncNow(ctx context.Context) (plugsync.Report, error) {
	if r.Syncer == nil {
		return plugsync.Report{}, errors.New("synk mot Tuya är avstängd (TUYA_ACCESS_ID/TUYA_ACCESS_SECRET saknas)")
	}
	r.syncMu.Lock() // background sync and POST /plugs/sync take turns
	defer r.syncMu.Unlock()
	sctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	rep, err := r.Syncer.Sync(sctx)

	for _, p := range rep.Added {
		where := p.IP + ", v" + p.Version
		if p.IP == "" {
			where = "inte hittat på nätverket än"
		}
		r.Log.Printf(" Nytt uttag från Tuya-appen: %s (%s)", p.Name, where)
	}
	for _, rn := range rep.Renamed {
		r.Log.Printf(" Uttag %d bytte namn i Tuya-appen: %s → %s", rn.ID, rn.From, rn.To)
	}
	for _, x := range rep.SensorsAdded {
		r.Log.Printf(" Ny sensor från Tuya-appen: %s (%s)", x.Name, cmpOr(x.Product, x.Category))
	}
	for _, rn := range rep.SensorsRenamed {
		r.Log.Printf(" Sensor %d bytte namn i Tuya-appen: %s → %s", rn.ID, rn.From, rn.To)
	}
	for _, x := range rep.IRDevicesAdded {
		r.Log.Printf(" Ny IR-apparat från Tuya-appen: %s (%s)", x.Name, cmpOr(x.Product, x.Category))
	}
	for _, rn := range rep.IRDevicesRenamed {
		r.Log.Printf(" IR-apparat %d bytte namn i Tuya-appen: %s → %s", rn.ID, rn.From, rn.To)
	}
	if len(rep.SensorsAdded) > 0 && r.Sensors != nil && r.SensorEvery > 0 {
		go r.Sensors.Poll(ctx) // first reading right away instead of at the next interval
	}
	for _, p := range rep.Updated {
		r.Log.Printf(" Uttag %d (%s) uppdaterat: %s, v%s", p.ID, p.Name, p.IP, p.Version)
	}
	warning := ""
	switch {
	case err != nil:
		warning = "Synk mot Tuya misslyckades: " + err.Error()
	case len(rep.NotFound) > 0:
		warning = "Hittar inte på nätverket: " + strings.Join(rep.NotFound, ", ") +
			" – är de strömsatta? I Docker: sätt LAN_SUBNET i .env om inga uttag hittats tidigare"
	}
	if warning != r.lastSyncLog {
		r.lastSyncLog = warning
		if warning != "" {
			r.Log.Printf(" %s", warning)
		} else if rep.Plugs > 0 { // the previous problem is gone
			r.Log.Printf(" Alla %d uttag i Tuya-kontot hittas igen", rep.Plugs)
		}
	}
	if err == nil && len(rep.Added)+len(rep.Updated)+len(rep.Renamed) > 0 {
		if rerr := r.ReloadPlugs(ctx); rerr != nil {
			r.Log.Printf(" kunde inte läsa uttag från databasen: %v", rerr)
		}
	}
	return rep, err
}

// syncLoop syncs every SyncEvery, but retries after 2 minutes while some plug from the
// app can't be found (Wi-Fi plugs in power-save mode sometimes don't answer).
func (r *Runner) syncLoop(ctx context.Context) {
	for {
		wait := r.SyncEvery
		if rep, err := r.SyncNow(ctx); err == nil && len(rep.NotFound) > 0 && wait > 2*time.Minute {
			wait = 2 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Start runs all background loops until ctx is cancelled.
func (r *Runner) Start(ctx context.Context) {
	go r.every(ctx, 20*time.Second, r.runSchedulesAndTimers)
	go r.every(ctx, time.Hour, func(ctx context.Context) {
		if _, err := r.Store.PruneSessions(ctx); err != nil {
			r.Log.Printf(" rensning av gamla inloggningar: %v", err)
		}
	})
	if r.PollInterval > 0 {
		go r.every(ctx, r.PollInterval, r.poll)
		go r.every(ctx, time.Hour, r.prune)
	}
	if r.Syncer != nil && r.SyncEvery > 0 {
		go r.syncLoop(ctx)
	}
	if r.Lights != nil && r.LightSyncEvery > 0 {
		go r.every(ctx, r.LightSyncEvery, func(ctx context.Context) { _, _ = r.Lights.Sync(ctx) })
	}
	if r.Sensors != nil && r.SensorEvery > 0 {
		go r.every(ctx, r.SensorEvery, r.Sensors.Poll)
		go r.every(ctx, time.Hour, r.Sensors.Prune)
	}
	if r.ReloadEvery > 0 {
		go r.every(ctx, r.ReloadEvery, func(ctx context.Context) {
			if err := r.ReloadPlugs(ctx); err != nil {
				r.Log.Printf(" kunde inte läsa uttag från databasen: %v", err)
			}
		})
	}
}

func (r *Runner) every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	t := time.NewTicker(d)
	defer t.Stop()
	fn(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

func (r *Runner) runSchedulesAndTimers(ctx context.Context) {
	now := time.Now().In(r.Loc)
	r.logSunTimes(now)

	schedules, err := r.Store.ListSchedules(ctx, store.Target{})
	if err != nil {
		r.Log.Printf(" scheman: %v", err)
	}
	for _, s := range schedules {
		if !s.Enabled {
			continue
		}
		due, date := scheduleDue(s, now, r.Place)
		if !due {
			continue
		}
		job := r.prepare(ctx, s.PlugID, s.GroupID)
		// Claim first so the schedule runs once even with several API instances.
		if ok, err := r.Store.ClaimSchedule(ctx, s.ID, date); err != nil || !ok {
			continue
		}
		r.run(ctx, job, s.Action, control.SourceSchedule, fmt.Sprintf("schema %d", s.ID))
	}

	timers, err := r.Store.DueTimers(ctx, now)
	if err != nil {
		r.Log.Printf(" timers: %v", err)
	}
	for _, t := range timers {
		job := r.prepare(ctx, t.PlugID, t.GroupID)
		if ok, err := r.Store.ClaimTimer(ctx, t.ID); err != nil || !ok {
			continue
		}
		r.run(ctx, job, t.Action, control.SourceTimer, fmt.Sprintf("timer %d", t.ID))
	}
}

// logSunTimes logs today's sunrise and sunset once per day (at the first tick after midnight,
// and at startup). Schedules don't depend on this – they compute the times for each day.
func (r *Runner) logSunTimes(now time.Time) {
	today := now.Format("2006-01-02")
	if r.Place == nil || r.sunLoggedFor == today {
		return
	}
	r.sunLoggedFor = today
	if rise, set, ok := sun.Times(now, *r.Place); ok {
		r.Log.Printf(" Sol %s: soluppgång %s, solnedgång %s", today,
			rise.Round(time.Minute).Format("15:04"), set.Round(time.Minute).Format("15:04"))
	} else {
		r.Log.Printf(" Sol %s: ingen soluppgång/solnedgång i dag", today)
	}
}

// job is what a schedule or timer acts on: one plug or a group.
type job struct {
	plugID  int
	plug    *plugs.Plug // nil if the plug couldn't be loaded
	group   *store.Group
	members []control.Member
	err     error // set if the target couldn't be prepared
}

func (r *Runner) prepare(ctx context.Context, plugID, groupID *int) job {
	switch {
	case groupID != nil:
		g, err := r.Store.GetGroup(ctx, strconv.Itoa(*groupID))
		if err != nil {
			return job{err: fmt.Errorf("grupp %d: %w", *groupID, err)}
		}
		members, err := control.GroupMembers(ctx, r.Store, r.Registry, g)
		if err == nil && hasUnloaded(members) {
			// Maybe added less than ReloadEvery ago – reload once and try again.
			if r.ReloadPlugs(ctx) == nil {
				members, err = control.GroupMembers(ctx, r.Store, r.Registry, g)
			}
		}
		return job{group: &g, members: members, err: err}
	case plugID != nil:
		return job{plugID: *plugID, plug: r.plug(ctx, *plugID)}
	}
	return job{err: fmt.Errorf("varken uttag eller grupp angivet")}
}

func hasUnloaded(ms []control.Member) bool {
	for _, m := range ms {
		if m.Plug == nil {
			return true
		}
	}
	return false
}

// plug looks a plug up, reloading from the database once if it isn't known yet
// (e.g. it was added less than ReloadEvery ago). Returns nil if it can't be used.
func (r *Runner) plug(ctx context.Context, id int) *plugs.Plug {
	if p, err := r.Registry.ByID(id); err == nil {
		return p
	}
	if err := r.ReloadPlugs(ctx); err != nil {
		return nil
	}
	p, _ := r.Registry.ByID(id)
	return p
}

func (r *Runner) run(ctx context.Context, j job, action string, src control.Source, what string) {
	a, err := plugs.ParseAction(action)
	if err == nil {
		err = j.err
	}
	if err != nil {
		r.Log.Printf(" %s: %v", what, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	if j.group != nil {
		if len(j.members) == 0 {
			r.Log.Printf(" %s: gruppen %s har inga uttag", what, j.group.Name)
			return
		}
		results := r.Controller.RunGroup(ctx, j.members, a, control.Origin{Source: src, GroupID: &j.group.ID})
		var failed []string
		for _, res := range results {
			if !res.OK {
				failed = append(failed, res.Name+": "+res.Error)
			}
		}
		if len(failed) > 0 {
			r.Log.Printf(" %s: %s %s – %d av %d misslyckades: %s", what, j.group.Name, a, len(failed), len(results), strings.Join(failed, "; "))
			return
		}
		r.Log.Printf(" %s: %s → %s (%d uttag)", what, j.group.Name, a, len(results))
		return
	}

	if j.plug == nil {
		msg := fmt.Sprintf("uttag %d kunde inte läsas in (kontrollera ip, version och local key)", j.plugID)
		r.Log.Printf(" %s: %s", what, msg)
		_ = r.Store.InsertEvent(ctx, store.Event{PlugID: j.plugID, Action: action, Source: string(src), Error: &msg})
		return
	}
	if _, err := r.Controller.Run(ctx, j.plug, a, control.Origin{Source: src}); err != nil { // Run records the event
		r.Log.Printf(" %s: %s %s misslyckades: %v", what, j.plug.Name, a, err)
		return
	}
	r.Log.Printf(" %s: %s → %s", what, j.plug.Name, a)
}

func (r *Runner) poll(ctx context.Context) {
	for _, p := range r.Registry.List() {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, err := p.Status(pctx)
		cancel()
		sample := store.StatusSample{PlugID: p.Num, Online: err == nil}
		if err == nil {
			sample.IsOn, sample.PowerW, sample.VoltageV, sample.CurrentMA = &st.On, st.PowerW, st.VoltageV, st.CurrentMA
		}
		if err := r.Store.InsertStatus(ctx, sample); err != nil {
			r.Log.Printf(" statushistorik: %v", err)
			return
		}
	}
}

func (r *Runner) prune(ctx context.Context) {
	if r.Retention <= 0 {
		return
	}
	if _, err := r.Store.PruneStatus(ctx, time.Now().Add(-r.Retention)); err != nil {
		r.Log.Printf(" rensning av statushistorik: %v", err)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
