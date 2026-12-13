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

	// Schedules and timers whose plugs didn't answer are tried again every RetryEvery for
	// RetryFor (0 = 30 s and 15 min).
	RetryEvery, RetryFor time.Duration

	sunLoggedFor string // date the sun times were last logged for
	lastSyncLog  string // what the last sync warned about, so it's logged only when it changes

	events func(ctx context.Context, plugID, limit int) ([]store.Event, error) // replaces Store.ListEvents in tests

	retryMu    sync.Mutex
	retryOwner map[string]uint64 // member → the retry that is trying it now
	retrySeq   uint64

	syncMu     sync.Mutex
	syncing    *syncCall // the sync in progress, nil if none
	lastSyncAt time.Time // when the last sync started
}

// syncCall is one sync; everyone who asks while it runs gets its result.
type syncCall struct {
	done chan struct{}
	rep  plugsync.Report
	err  error
}

// minSyncGap keeps a plug that went offline from starting syncs back to back.
const minSyncGap = time.Minute

// SyncSoon starts a sync in the background unless one ran in the last minute, e.g. when a
// plug stops answering (it may have a new IP address after a router restart).
func (r *Runner) SyncSoon(ctx context.Context) {
	if r.Syncer == nil {
		return
	}
	r.syncMu.Lock()
	recent := r.syncing != nil || time.Since(r.lastSyncAt) < minSyncGap
	r.syncMu.Unlock()
	if !recent {
		go func() { _, _ = r.SyncNow(ctx) }()
	}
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
// and reloads. If a sync is already running, it waits for that one and returns its result.
// The sync isn't stopped if ctx is cancelled (e.g. the app gave up waiting): it finishes in
// the background.
func (r *Runner) SyncNow(ctx context.Context) (plugsync.Report, error) {
	if r.Syncer == nil {
		return plugsync.Report{}, errors.New("synk mot Tuya är avstängd (TUYA_ACCESS_ID/TUYA_ACCESS_SECRET saknas)")
	}
	r.syncMu.Lock()
	call := r.syncing
	if call == nil {
		call = &syncCall{done: make(chan struct{})}
		r.syncing, r.lastSyncAt = call, time.Now()
		go func() {
			call.rep, call.err = r.sync(context.WithoutCancel(ctx))
			r.syncMu.Lock()
			r.syncing = nil
			r.syncMu.Unlock()
			close(call.done)
		}()
	}
	r.syncMu.Unlock()
	select {
	case <-call.done:
		return call.rep, call.err
	case <-ctx.Done():
		return plugsync.Report{}, ctx.Err()
	}
}

// sync runs one sync. New and changed plugs are always logged; problems only when they change.
func (r *Runner) sync(ctx context.Context) (plugsync.Report, error) {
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
	default:
		var parts []string
		if len(rep.Offline) > 0 {
			parts = append(parts, "Offline även i Tuya-appen: "+strings.Join(rep.Offline, ", ")+
				" – kontrollera att de har ström och Wi-Fi")
		}
		if len(rep.NotFound) > 0 {
			parts = append(parts, "Hittar inte på nätverket: "+strings.Join(rep.NotFound, ", ")+
				" – är de strömsatta? I Docker: sätt LAN_SUBNET i .env om inga uttag hittats tidigare")
		}
		warning = strings.Join(parts, ". ")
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
// app can't be found or is offline (Wi-Fi plugs in power-save mode sometimes don't answer,
// and a plug that comes back may have a new IP address).
func (r *Runner) syncLoop(ctx context.Context) {
	for {
		wait := r.SyncEvery
		if rep, err := r.SyncNow(ctx); err == nil && len(rep.NotFound)+len(rep.Offline) > 0 && wait > 2*time.Minute {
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
	outer := ctx // retries outlive this attempt
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	if j.group != nil {
		if len(j.members) == 0 {
			r.Log.Printf(" %s: gruppen %s har inga uttag", what, j.group.Name)
			return
		}
		o := control.Origin{Source: src, GroupID: &j.group.ID}
		results := r.Controller.RunGroup(ctx, j.members, a, o)
		var failed []string
		var retry []control.Member
		for i, res := range results {
			if !res.OK {
				failed = append(failed, res.Name+": "+res.Error)
				if m := j.members[i]; m.Retryable() {
					retry = append(retry, m)
				}
			}
		}
		if len(failed) > 0 {
			r.Log.Printf(" %s: %s %s – %d av %d misslyckades: %s", what, j.group.Name, a, len(failed), len(results), strings.Join(failed, "; "))
			if ra, ok := resolvedAction(a, results); ok && len(retry) > 0 {
				go r.RetryLater(outer, retry, ra, o, what)
			}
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
		if a != plugs.ActionToggle { // a toggle can't be repeated safely: its target is unknown
			go r.RetryLater(outer, []control.Member{{ID: j.plug.Num, Name: j.plug.Name, Plug: j.plug}}, a, control.Origin{Source: src}, what)
		}
		return
	}
	r.Log.Printf(" %s: %s → %s", what, j.plug.Name, a)
}

// poll reads every plug at once (a plug that doesn't answer takes a while with its retries)
// and saves the samples.
func (r *Runner) poll(ctx context.Context) {
	list := r.Registry.List()
	samples := make([]store.StatusSample, len(list))
	var wg sync.WaitGroup
	for i, p := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			st, err := p.Status(pctx)
			samples[i] = store.StatusSample{PlugID: p.Num, Online: err == nil}
			if err == nil {
				samples[i].IsOn, samples[i].PowerW, samples[i].VoltageV, samples[i].CurrentMA = &st.On, st.PowerW, st.VoltageV, st.CurrentMA
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return // shutting down: the samples are incomplete
	}
	for _, sample := range samples {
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

// resolvedAction turns a group toggle into on or off, from what the members that answered
// were switched to. ok is false if none answered.
func resolvedAction(a plugs.Action, results []control.Result) (plugs.Action, bool) {
	if a != plugs.ActionToggle {
		return a, true
	}
	for _, res := range results {
		if res.OK && res.On != nil {
			if *res.On {
				return plugs.ActionOn, true
			}
			return plugs.ActionOff, true
		}
	}
	return a, false
}

// RetryLater tries members that failed again every RetryEvery, for at most RetryFor. A plug
// that has been switched by something else since (the app, another schedule) is left alone,
// so an old schedule doesn't undo what someone just did; so is a member a newer retry has
// taken over (e.g. "on" and then "off" with Alexa while a plug is offline). Used by schedules,
// timers and Alexa; ctx should outlive the request that failed.
func (r *Runner) RetryLater(ctx context.Context, members []control.Member, a plugs.Action, o control.Origin, what string) {
	every, total := r.RetryEvery, r.RetryFor
	if every <= 0 {
		every = 30 * time.Second
	}
	if total <= 0 {
		total = 15 * time.Minute
	}
	baseline := map[int]int64{} // the latest event for each plug before retrying
	for _, m := range members {
		if m.Plug != nil {
			baseline[m.ID] = r.latestEventID(ctx, m.ID)
		}
	}
	mine := r.claimRetry(members)
	defer r.releaseRetry(mine)
	start := time.Now()
	r.Log.Printf(" %s: försöker igen med %s var %s i upp till %s", what, memberNames(members), every, total)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		var left []control.Member
		for _, m := range members {
			if !r.ownsRetry(m, mine) {
				r.Log.Printf(" %s: ett nyare kommando försöker nu med %s – slutar", what, m.Name)
				continue
			}
			if m.Plug != nil && r.switchedSince(ctx, m.ID, baseline[m.ID]) {
				r.Log.Printf(" %s: %s har styrts av något annat sedan – försöker inte igen", what, m.Name)
				continue
			}
			left = append(left, m)
		}
		if len(left) == 0 {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		results := r.Controller.RunGroup(rctx, left, a, o)
		cancel()
		members = members[:0]
		for i, res := range results {
			if res.OK {
				r.Log.Printf(" %s: %s → %s (efter %s)", what, res.Name, a, time.Since(start).Round(time.Second))
				baseline[left[i].ID] = r.latestEventID(ctx, left[i].ID) // our own success
			} else {
				members = append(members, left[i])
			}
		}
		if len(members) == 0 {
			return
		}
		if time.Since(start)+every > total {
			r.Log.Printf(" %s: ger upp – %s svarar fortfarande inte", what, memberNames(members))
			return
		}
	}
}

// retryKey identifies a member across retries: plugs and lights have separate ids.
func retryKey(m control.Member) string {
	if m.IsLight() {
		return fmt.Sprintf("light:%d", m.ID)
	}
	return fmt.Sprintf("plug:%d", m.ID)
}

// claimRetry makes a new retry the owner of its members; an older retry of the same member
// stops trying it.
func (r *Runner) claimRetry(members []control.Member) uint64 {
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	if r.retryOwner == nil {
		r.retryOwner = map[string]uint64{}
	}
	r.retrySeq++
	for _, m := range members {
		r.retryOwner[retryKey(m)] = r.retrySeq
	}
	return r.retrySeq
}

func (r *Runner) ownsRetry(m control.Member, id uint64) bool {
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	return r.retryOwner[retryKey(m)] == id
}

func (r *Runner) releaseRetry(id uint64) {
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	for k, v := range r.retryOwner {
		if v == id {
			delete(r.retryOwner, k)
		}
	}
}

// latestEventID is the id of the plug's latest event (0 if none or unknown).
func (r *Runner) latestEventID(ctx context.Context, plugID int) int64 {
	if r.events == nil && r.Store == nil {
		return 0
	}
	events, err := r.listEvents(ctx, plugID, 1)
	if err != nil || len(events) == 0 {
		return 0
	}
	return events[0].ID
}

// switchedSince reports whether the plug was switched successfully after event id since.
func (r *Runner) switchedSince(ctx context.Context, plugID int, since int64) bool {
	events, err := r.listEvents(ctx, plugID, 10)
	if err != nil {
		return false
	}
	for _, e := range events {
		if e.ID > since && e.Success {
			return true
		}
	}
	return false
}

func (r *Runner) listEvents(ctx context.Context, plugID, limit int) ([]store.Event, error) {
	if r.events != nil {
		return r.events(ctx, plugID, limit)
	}
	return r.Store.ListEvents(ctx, plugID, limit)
}

func memberNames(ms []control.Member) string {
	names := make([]string, len(ms))
	for i, m := range ms {
		names[i] = m.Name
	}
	return strings.Join(names, ", ")
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
