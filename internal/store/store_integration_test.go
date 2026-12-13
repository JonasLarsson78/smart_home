package store_test

// Runs against a real MySQL. Skipped unless TEST_DB_HOST is set, e.g.:
//
//	docker run -d --name mysql-test -e MYSQL_ROOT_PASSWORD=test -p 127.0.0.1:3399:3306 mysql:8.4
//	TEST_DB_HOST=127.0.0.1 TEST_DB_PORT=3399 TEST_DB_PASSWORD=test go test ./internal/store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/auth"
	"github.com/jonas/go_api/internal/db"
	"github.com/jonas/go_api/internal/store"
)

func openTestDB(t *testing.T) *store.Store {
	t.Helper()
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set")
	}
	b := make([]byte, 4)
	rand.Read(b)
	cfg := db.Config{Host: host, Port: os.Getenv("TEST_DB_PORT"), User: "root", Password: os.Getenv("TEST_DB_PASSWORD"),
		Name: "go_api_test_" + hex.EncodeToString(b), TLS: "false"}
	ctx := context.Background()
	d, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.ExecContext(ctx, "DROP DATABASE `"+cfg.Name+"`")
		d.Close()
	})
	// Opening again must be a no-op (migrations already applied).
	d2, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	d2.Close()
	return store.New(d)
}

func TestStoreIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()

	// plugs
	if err := s.UpsertPlug(ctx, store.Plug{ID: 1, Name: "Kontor", DeviceID: "dev1", LocalKey: "0123456789abcdef", IP: "10.0.0.80", Version: "3.3"}); err != nil { // gitleaks:allow (dummy test key)
		t.Fatal(err)
	}
	// re-run of setup without IP must keep the IP
	if err := s.UpsertPlug(ctx, store.Plug{Name: "Kontor", DeviceID: "dev1", LocalKey: "fedcba9876543210"}); err != nil { // gitleaks:allow (dummy test key)
		t.Fatal(err)
	}
	if err := s.UpsertPlug(ctx, store.Plug{Name: "Kontor", DeviceID: "dev2", LocalKey: "x"}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate name: err = %v", err)
	}
	plugs, _ := s.ListPlugs(ctx)
	if len(plugs) != 1 || plugs[0].IP != "10.0.0.80" || plugs[0].LocalKey != "fedcba9876543210" { // gitleaks:allow (dummy test key)
		t.Fatalf("plugs = %+v", plugs)
	}
	name := "Fönster"
	if err := s.UpdatePlug(ctx, 1, store.PlugUpdate{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdatePlug(ctx, 1, store.PlugUpdate{Name: &name}); err != nil { // no change is fine
		t.Fatalf("unchanged update: %v", err)
	}
	if err := s.UpdatePlug(ctx, 99, store.PlugUpdate{Name: &name}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing plug: %v", err)
	}

	// api clients
	plain, hash, _ := auth.NewAPIKey()
	_ = plain
	if err := s.CreateClient(ctx, auth.Client{ID: "abc", Name: "jonas", Hash: hash, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if c, ok := s.LookupByHash(ctx, hash); !ok || c.Name != "jonas" || c.Revoked {
		t.Fatalf("lookup = %+v %v", c, ok)
	}
	if _, ok := s.LookupByHash(ctx, "nope"); ok {
		t.Fatal("unknown hash found")
	}
	if _, err := s.RevokeClient(ctx, "abc"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.LookupByHash(ctx, hash); !c.Revoked {
		t.Fatal("not revoked")
	}
	if active, total, _ := s.CountClients(ctx); active != 0 || total != 1 {
		t.Fatalf("count = %d/%d", active, total)
	}

	// events
	on, errMsg := true, "offline"
	s.InsertEvent(ctx, store.Event{PlugID: 1, Action: "on", Source: "api", ClientName: &name, Success: true, IsOn: &on})
	s.InsertEvent(ctx, store.Event{PlugID: 1, Action: "off", Source: "timer", Success: false, Error: &errMsg})
	events, err := s.ListEvents(ctx, 1, 10)
	if err != nil || len(events) != 2 || events[0].Action != "off" || events[0].Error == nil || events[1].IsOn == nil {
		t.Fatalf("events = %+v, %v", events, err)
	}

	// status
	s.InsertStatus(ctx, store.StatusSample{PlugID: 1, Online: true, IsOn: &on})
	s.InsertStatus(ctx, store.StatusSample{PlugID: 1, Online: false})
	samples, err := s.ListStatus(ctx, 1, time.Now().Add(-time.Hour))
	if err != nil || len(samples) != 2 || !samples[0].Online || samples[1].IsOn != nil {
		t.Fatalf("status = %+v, %v", samples, err)
	}
	if n, err := s.PruneStatus(ctx, time.Now().Add(time.Minute)); err != nil || n != 2 {
		t.Fatalf("prune = %d, %v", n, err)
	}

	// schedules: claim only once per day
	sid, err := s.CreateSchedule(ctx, store.Target{PlugID: 1}, store.Schedule{Action: "on", TimeOfDay: ptr("07:00"), Weekdays: 0x1f, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ClaimSchedule(ctx, sid, "2026-12-10"); !ok {
		t.Fatal("first claim failed")
	}
	if ok, _ := s.ClaimSchedule(ctx, sid, "2026-12-10"); ok {
		t.Fatal("second claim on same day succeeded")
	}
	if ok, _ := s.ClaimSchedule(ctx, sid, "2026-12-11"); !ok {
		t.Fatal("claim next day failed")
	}
	s.SetScheduleEnabled(ctx, sid, false)
	if ok, _ := s.ClaimSchedule(ctx, sid, "2026-12-12"); ok {
		t.Fatal("disabled schedule claimed")
	}
	got, err := s.GetSchedule(ctx, sid)
	if err != nil || got.TimeOfDay == nil || *got.TimeOfDay != "07:00" || got.SunEvent != nil || got.Weekdays != 0x1f || got.Enabled || *got.LastRunDate != "2026-12-11" ||
		got.PlugID == nil || *got.PlugID != 1 || got.GroupID != nil {
		t.Fatalf("schedule = %+v, %v", got, err)
	}

	// timers
	past, _ := s.CreateTimer(ctx, store.Target{PlugID: 1}, time.Now().Add(-time.Second), "off")
	s.CreateTimer(ctx, store.Target{PlugID: 1}, time.Now().Add(time.Hour), "on")
	due, err := s.DueTimers(ctx, time.Now())
	if err != nil || len(due) != 1 || due[0].ID != past {
		t.Fatalf("due = %+v, %v", due, err)
	}
	if ok, _ := s.ClaimTimer(ctx, past); !ok {
		t.Fatal("claim timer failed")
	}
	if ok, _ := s.ClaimTimer(ctx, past); ok {
		t.Fatal("timer claimed twice")
	}
	if pending, _ := s.ListTimers(ctx, store.Target{PlugID: 1}, true); len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}

	// deleting the plug cascades
	if err := s.DeleteSchedule(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSchedule(ctx, sid); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestGroupsIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	for i, name := range []string{"Fönster", "Taklampa", "Golvlampa"} {
		if err := s.UpsertPlug(ctx, store.Plug{Name: name, DeviceID: "dev" + name, LocalKey: "0123456789abcdef", IP: "10.0.0." + string(rune('1'+i))}); err != nil { // gitleaks:allow (dummy test key)
			t.Fatal(err)
		}
	}

	id, err := s.CreateGroup(ctx, store.NewGroup{Name: "Kontor", Icon: ptr("🖥️"), IconColor: ptr("#f59e0b"), AlexaName: ptr("office"), PlugIDs: []int{1, 2, 2}}) // duplicate member is ignored
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, store.NewGroup{Name: "Kontor"}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate group name: %v", err)
	}
	if _, err := s.CreateGroup(ctx, store.NewGroup{Name: "Annan", AlexaName: ptr("office")}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate Alexa name: %v", err)
	}
	if _, err := s.CreateGroup(ctx, store.NewGroup{Name: "Trasig", PlugIDs: []int{99}}); err == nil {
		t.Fatal("unknown plug accepted")
	}
	if gs, _ := s.ListGroups(ctx); len(gs) != 1 { // the failed create must be rolled back
		t.Fatalf("groups after failed create = %+v", gs)
	}
	tomID, _ := s.CreateGroup(ctx, store.NewGroup{Name: "Tom"})

	g, err := s.GetGroup(ctx, "Kontor")
	if err != nil || g.ID != id || len(g.PlugIDs) != 2 || g.Icon == nil || *g.Icon != "🖥️" || g.IconColor == nil || *g.IconColor != "#f59e0b" ||
		g.AlexaName == nil || *g.AlexaName != "office" {
		t.Fatalf("GetGroup = %+v, %v", g, err)
	}
	for _, name := range []string{"kontor", "KONTOR", "office", "Office", " office "} { // any case, and the Alexa name
		if g, err := s.GetGroup(ctx, name); err != nil || g.ID != id {
			t.Errorf("GetGroup(%q) = %d, %v", name, g.ID, err)
		}
	}
	newName := "Arbetsrum"
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Name: &newName, PlugIDs: []int{2, 3}}); err != nil {
		t.Fatal(err)
	}
	g, _ = s.GetGroup(ctx, strconv.Itoa(id))
	if g.Name != "Arbetsrum" || len(g.PlugIDs) != 2 || g.PlugIDs[0] != 2 || g.PlugIDs[1] != 3 || *g.Icon != "🖥️" {
		t.Fatalf("after update = %+v", g)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Icon: ptr("briefcase")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); *g.Icon != "briefcase" || len(g.PlugIDs) != 2 || *g.IconColor != "#f59e0b" {
		t.Fatalf("after icon change = %+v", g)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Icon: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); g.Icon != nil || g.IconColor == nil {
		t.Fatalf("icon not removed (or colour lost): %+v", g)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{IconColor: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); g.IconColor != nil {
		t.Fatalf("colour not removed: %+v", g)
	}
	if err := s.UpdateGroup(ctx, tomID, store.GroupUpdate{AlexaName: ptr("office")}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate Alexa name in update: %v", err)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{AlexaName: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); g.AlexaName != nil {
		t.Fatalf("Alexa name not removed: %+v", g)
	}
	if err := s.UpdateGroup(ctx, 999, store.GroupUpdate{Name: &newName}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update missing group: %v", err)
	}
	if tom, _ := s.GetGroup(ctx, "Tom"); len(tom.PlugIDs) != 0 || tom.PlugIDs == nil {
		t.Fatalf("empty group = %+v", tom)
	}

	// events made through the group
	s.InsertEvent(ctx, store.Event{PlugID: 2, Action: "off", Source: "api", GroupID: &id, Success: true})
	s.InsertEvent(ctx, store.Event{PlugID: 3, Action: "off", Source: "api", Success: true})
	ge, err := s.ListGroupEvents(ctx, id, 10)
	if err != nil || len(ge) != 1 || ge[0].PlugID != 2 || *ge[0].GroupID != id {
		t.Fatalf("group events = %+v, %v", ge, err)
	}

	// schedules and timers for the group
	gsid, err := s.CreateSchedule(ctx, store.Target{GroupID: id}, store.Schedule{Action: "off", TimeOfDay: ptr("23:00"), Weekdays: 0x7f, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	gs, _ := s.GetSchedule(ctx, gsid)
	if gs.GroupID == nil || *gs.GroupID != id || gs.PlugID != nil {
		t.Fatalf("group schedule = %+v", gs)
	}
	s.CreateSchedule(ctx, store.Target{PlugID: 1}, store.Schedule{Action: "on", SunEvent: ptr("sunset"), Offset: -30, Weekdays: 0x7f, Enabled: true})
	if list, _ := s.ListSchedules(ctx, store.Target{GroupID: id}); len(list) != 1 {
		t.Fatalf("group schedules = %+v", list)
	}
	if all, _ := s.ListSchedules(ctx, store.Target{}); len(all) != 2 {
		t.Fatalf("all schedules = %+v", all)
	}
	s.CreateTimer(ctx, store.Target{GroupID: id}, time.Now().Add(-time.Second), "off")
	due, _ := s.DueTimers(ctx, time.Now())
	if len(due) != 1 || due[0].GroupID == nil || *due[0].GroupID != id || due[0].PlugID != nil {
		t.Fatalf("due group timer = %+v", due)
	}

	// deleting the group keeps plugs and events, but clears the event's group
	// and removes the group's schedules and timers
	if err := s.DeleteGroup(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ps, _ := s.ListPlugs(ctx); len(ps) != 3 {
		t.Fatal("plugs deleted with group")
	}
	if ev, _ := s.ListEvents(ctx, 2, 10); len(ev) != 1 || ev[0].GroupID != nil {
		t.Fatalf("event after group delete = %+v", ev)
	}
	all, _ := s.ListSchedules(ctx, store.Target{})
	if len(all) != 1 || all[0].PlugID == nil || all[0].SunEvent == nil || *all[0].SunEvent != "sunset" ||
		all[0].Offset != -30 || all[0].TimeOfDay != nil {
		t.Fatalf("schedules after group delete = %+v", all)
	}
	if left, _ := s.ListTimers(ctx, store.Target{}, false); len(left) != 0 {
		t.Fatalf("timers after group delete = %+v", left)
	}
}

func ptr[T any](v T) *T { return &v }

func TestUpsertPlugFollowsAppName(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	up := func(p store.Plug) error { return s.UpsertPlug(ctx, p) }
	names := func() []string {
		ps, err := s.ListPlugs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.Name+"|"+p.AppName)
		}
		return out
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(up(store.Plug{Name: "Sovrum", DeviceID: "a", LocalKey: "k", IP: "10.0.0.1"}))
	must(up(store.Plug{Name: "Kök", DeviceID: "b", LocalKey: "k", IP: "10.0.0.2"}))

	must(up(store.Plug{Name: "Sovrum - Fönster", DeviceID: "a", LocalKey: "k"})) // renamed in the app
	if got := names(); got[0] != "Sovrum - Fönster|Sovrum - Fönster" {
		t.Fatalf("after app rename: %v", got)
	}

	id := 2
	ps, _ := s.ListPlugs(ctx)
	for _, p := range ps {
		if p.DeviceID == "b" {
			id = p.ID
		}
	}
	n := "Mitt kök"
	must(s.UpdatePlug(ctx, id, store.PlugUpdate{Name: &n})) // renamed via the API
	must(up(store.Plug{Name: "Köket", DeviceID: "b", LocalKey: "k2"}))
	if got := names(); got[1] != "Mitt kök|Köket" {
		t.Fatalf("API name must be kept: %v", got)
	}

	// App name taken by another plug: the rest is saved, the name kept.
	must(up(store.Plug{Name: "Hall", DeviceID: "c", LocalKey: "k", IP: "10.0.0.3"}))
	err := up(store.Plug{Name: "Mitt kök", DeviceID: "c", LocalKey: "k3", IP: "10.0.0.4"})
	if !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("err = %v", err)
	}
	ps, _ = s.ListPlugs(ctx)
	if c := ps[2]; c.Name != "Hall" || c.IP != "10.0.0.4" || c.LocalKey != "k3" {
		t.Fatalf("plug c = %+v", c)
	}

	// Legacy row without app_name follows the app.
	_, err = s.DB.ExecContext(ctx, "UPDATE plugs SET app_name = NULL WHERE device_id = 'c'")
	must(err)
	must(up(store.Plug{Name: "Hallen", DeviceID: "c", LocalKey: "k3"}))
	if got := names(); got[2] != "Hallen|Hallen" {
		t.Fatalf("legacy: %v", got)
	}
}

func TestSensorsIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.UpsertSensor(ctx, store.Sensor{Name: "Termometer", DeviceID: "t1", Category: "wsdcg", Scales: `{"va_temperature":1}`}))
	must(s.UpsertSensor(ctx, store.Sensor{Name: "Termometer 2", DeviceID: "t2", Category: "wsdcg"}))
	if err := s.UpsertSensor(ctx, store.Sensor{Name: "Termometer", DeviceID: "t3", Category: "wsdcg"}); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate name: %v", err)
	}
	list, err := s.ListSensors(ctx)
	must(err)
	if len(list) != 2 || list[0].Scales != `{"va_temperature":1}` || list[1].Scales != "{}" || list[0].AppName != "Termometer" {
		t.Fatalf("list = %+v", list)
	}
	id := list[0].ID

	// App rename is followed; empty scales don't overwrite.
	must(s.UpsertSensor(ctx, store.Sensor{Name: "Vardagsrum", DeviceID: "t1", Category: "wsdcg"}))
	x, err := s.GetSensor(ctx, "Vardagsrum")
	must(err)
	if x.ID != id || x.Scales != `{"va_temperature":1}` {
		t.Fatalf("after rename: %+v", x)
	}
	// API rename sticks.
	must(s.RenameSensor(ctx, id, "Mitt vardagsrum"))
	must(s.UpsertSensor(ctx, store.Sensor{Name: "Vardagsrummet", DeviceID: "t1", Category: "wsdcg"}))
	if x, _ = s.GetSensor(ctx, strconv.Itoa(id)); x.Name != "Mitt vardagsrum" {
		t.Fatalf("API name lost: %+v", x)
	}
	if err := s.RenameSensor(ctx, id, "Termometer 2"); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("rename to taken: %v", err)
	}
	if err := s.RenameSensor(ctx, 999, "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rename missing: %v", err)
	}

	f := func(v float64) *float64 { return &v }
	b := "high"
	must(s.InsertSensorReading(ctx, store.SensorReading{SensorID: id, Online: true, TemperatureC: f(20.5), HumidityPct: f(30), Battery: &b}))
	time.Sleep(10 * time.Millisecond)
	must(s.InsertSensorReading(ctx, store.SensorReading{SensorID: id, Online: true, TemperatureC: f(23.4), HumidityPct: f(27)}))
	must(s.InsertSensorReading(ctx, store.SensorReading{SensorID: list[1].ID, Online: false}))

	latest, err := s.LatestSensorReadings(ctx)
	must(err)
	if l := latest[id]; len(latest) != 2 || *l.TemperatureC != 23.4 || l.Battery != nil {
		t.Fatalf("latest = %+v", latest)
	}
	hist, err := s.ListSensorReadings(ctx, id, time.Now().Add(-time.Hour))
	must(err)
	if len(hist) != 2 || *hist[0].TemperatureC != 20.5 || *hist[0].Battery != "high" {
		t.Fatalf("history = %+v", hist)
	}
	n, err := s.PruneSensorReadings(ctx, time.Now().Add(time.Minute))
	must(err)
	if n != 3 {
		t.Fatalf("pruned %d, want 3", n)
	}
}

func TestUsersIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id, err := s.CreateUser(ctx, " Jonas@Example.com ", "Jonas", "hash1")
	must(err)
	if _, err := s.CreateUser(ctx, "jonas@example.com", "", "x"); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate e-mail: %v", err)
	}
	u, err := s.UserByEmail(ctx, "JONAS@example.com")
	must(err)
	if u.ID != id || u.Email != "jonas@example.com" || u.PasswordHash != "hash1" || u.LastLoginAt != nil {
		t.Fatalf("user = %+v", u)
	}

	// Log in twice (two devices); the token resolves to the user via the auth lookup.
	_, err = s.CreateSession(ctx, id, "hashA", "Safari", time.Hour)
	must(err)
	_, err = s.CreateSession(ctx, id, "hashB", "Chrome", time.Hour)
	must(err)
	if c, ok := s.LookupToken(ctx, "hashA"); !ok || c.ID != "u"+strconv.Itoa(id) || c.Name != "Jonas" {
		t.Fatalf("lookup = %+v %v", c, ok)
	}
	if u, _ = s.UserByID(ctx, id); u.LastLoginAt == nil {
		t.Fatal("last login not set")
	}
	if _, ok := s.LookupToken(ctx, "okänd"); ok {
		t.Fatal("unknown token accepted")
	}

	// Logout of one device.
	must(s.DeleteSession(ctx, "hashA"))
	if _, ok := s.LookupToken(ctx, "hashA"); ok {
		t.Fatal("logged-out token works")
	}
	if _, ok := s.LookupToken(ctx, "hashB"); !ok {
		t.Fatal("other device logged out")
	}

	// Disabling logs out everywhere and blocks lookups.
	must(s.SetUserDisabled(ctx, id, true))
	if _, ok := s.LookupToken(ctx, "hashB"); ok {
		t.Fatal("disabled user's token works")
	}
	must(s.SetUserDisabled(ctx, id, false))

	// Expired sessions don't work and are pruned.
	_, err = s.CreateSession(ctx, id, "hashOld", "", -time.Minute)
	must(err)
	if _, ok := s.LookupToken(ctx, "hashOld"); ok {
		t.Fatal("expired token works")
	}
	if n, err := s.PruneSessions(ctx); err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}

	// New password logs out everywhere.
	_, err = s.CreateSession(ctx, id, "hashC", "", time.Hour)
	must(err)
	must(s.SetUserPassword(ctx, id, "hash2"))
	if _, ok := s.LookupToken(ctx, "hashC"); ok {
		t.Fatal("token survived password change")
	}
	if err := s.SetUserPassword(ctx, 999, "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	list, err := s.ListUsers(ctx)
	must(err)
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
	must(s.DeleteUser(ctx, id))
	if _, err := s.UserByID(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted user found: %v", err)
	}
}

func TestIRDevicesIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	for _, x := range []store.IRDevice{
		{Name: "TV", DeviceID: "tv1", Category: "infrared_tv", Product: "TV"},
		{Name: "TV Box", DeviceID: "box1", Category: "infrared_box", Product: "TV box"},
	} {
		if err := s.UpsertIRDevice(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	// Renamed in the app: followed. Renamed via the API: kept.
	if err := s.UpsertIRDevice(ctx, store.IRDevice{Name: "LG", DeviceID: "tv1", Category: "infrared_tv"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameIRDevice(ctx, 2, "Apple TV"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertIRDevice(ctx, store.IRDevice{Name: "Box", DeviceID: "box1", Category: "infrared_box"}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListIRDevices(ctx)
	if len(list) != 2 || list[0].Name != "LG" || list[1].Name != "Apple TV" {
		t.Fatalf("ir devices = %+v", list)
	}
	if err := s.RenameIRDevice(ctx, 2, "LG"); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate name: %v", err)
	}

	id, err := s.CreateGroup(ctx, store.NewGroup{Name: "TV", IR: []store.GroupIR{
		{ID: 2, On: []string{"menu", "ok"}, Off: []string{}},
		{ID: 1, On: []string{}, Off: []string{"power"}},
		{ID: 2, On: []string{"power"}}, // listed twice: the first entry is kept
	}})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetGroup(ctx, "TV")
	if g.ID != id || len(g.IR) != 2 || g.IR[0].ID != 2 || strings.Join(g.IR[0].On, ",") != "menu,ok" ||
		len(g.IR[0].Off) != 0 || g.IR[1].ID != 1 || len(g.IR[1].On) != 0 || strings.Join(g.IR[1].Off, ",") != "power" {
		t.Fatalf("group = %+v", g)
	}
	// Changing the plugs leaves the IR devices; IR nil leaves them too.
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Name: ptr("TV-hörna")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); len(g.IR) != 2 {
		t.Fatalf("IR lost: %+v", g)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{IR: []store.GroupIR{{ID: 1, On: []string{"power"}, Off: []string{"power"}}}}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); len(g.IR) != 1 || g.IR[0].ID != 1 {
		t.Fatalf("IR not replaced: %+v", g)
	}
	if _, err := s.CreateGroup(ctx, store.NewGroup{Name: "Trasig IR", IR: []store.GroupIR{{ID: 99}}}); err == nil {
		t.Fatal("unknown IR device accepted")
	}
}

func TestLightsIntegration(t *testing.T) {
	s := openTestDB(t)
	ctx := context.Background()
	for _, x := range []store.Light{
		{Name: "TV Backlight", Device: "AA", SKU: "H6099"},
		{Name: "Golvlampa", Device: "BB", SKU: "H6008"},
	} {
		if err := s.UpsertLight(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	// Renamed in the app: followed. Renamed via the API: kept.
	if err := s.UpsertLight(ctx, store.Light{Name: "Lamplist", Device: "AA", SKU: "H6099"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameLight(ctx, 2, "Hörnlampa"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertLight(ctx, store.Light{Name: "Floor", Device: "BB", SKU: "H6008"}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListLights(ctx)
	if len(list) != 2 || list[0].Name != "Lamplist" || list[1].Name != "Hörnlampa" || list[0].SKU != "H6099" {
		t.Fatalf("lights = %+v", list)
	}
	if err := s.RenameLight(ctx, 2, "Lamplist"); !errors.Is(err, store.ErrDuplicate) {
		t.Fatalf("duplicate name: %v", err)
	}
	if x, err := s.GetLight(ctx, "Hörnlampa"); err != nil || x.ID != 2 {
		t.Fatalf("GetLight = %+v, %v", x, err)
	}

	b, k := 40, 2700
	id, err := s.CreateGroup(ctx, store.NewGroup{Name: "TV", Lights: []store.GroupLight{
		{ID: 1, Brightness: &b, Color: ptr("#ff8800")},
		{ID: 2, Kelvin: &k},
		{ID: 1}, // listed twice: the first entry is kept
	}})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetGroup(ctx, "TV")
	if g.ID != id || len(g.Lights) != 2 || g.Lights[0].ID != 1 || *g.Lights[0].Brightness != 40 ||
		*g.Lights[0].Color != "#ff8800" || g.Lights[0].Kelvin != nil || g.Lights[1].ID != 2 || *g.Lights[1].Kelvin != 2700 {
		t.Fatalf("group = %+v", g)
	}
	// Other changes leave the lights; Lights replaces them.
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Name: ptr("TV-hörna")}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); len(g.Lights) != 2 {
		t.Fatalf("lights lost: %+v", g)
	}
	if err := s.UpdateGroup(ctx, id, store.GroupUpdate{Lights: []store.GroupLight{{ID: 2}}}); err != nil {
		t.Fatal(err)
	}
	if g, _ = s.GetGroup(ctx, strconv.Itoa(id)); len(g.Lights) != 1 || g.Lights[0].ID != 2 || g.Lights[0].Kelvin != nil {
		t.Fatalf("lights not replaced: %+v", g)
	}
	if _, err := s.CreateGroup(ctx, store.NewGroup{Name: "Trasig lampa", Lights: []store.GroupLight{{ID: 99}}}); err == nil {
		t.Fatal("unknown light accepted")
	}
}
