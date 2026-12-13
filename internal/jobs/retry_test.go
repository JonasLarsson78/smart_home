package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/control"
	"github.com/jonas/go_api/internal/plugs"
	"github.com/jonas/go_api/internal/plugsync"
	"github.com/jonas/go_api/internal/store"
	"github.com/jonas/go_api/internal/tuya"
	"github.com/jonas/go_api/internal/tuyacloud"
)

// eventLog is an in-memory event table: control records into it, the retry reads it.
type eventLog struct {
	mu     sync.Mutex
	events []store.Event
}

func (l *eventLog) InsertEvent(_ context.Context, e store.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.ID = int64(len(l.events) + 1)
	l.events = append(l.events, e)
	return nil
}

func (l *eventLog) list(_ context.Context, plugID, limit int) ([]store.Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []store.Event
	for i := len(l.events) - 1; i >= 0 && len(out) < limit; i-- {
		if l.events[i].PlugID == plugID {
			out = append(out, l.events[i])
		}
	}
	return out, nil
}

// sleepyDev doesn't answer the first `fails` calls.
type sleepyDev struct {
	mu    sync.Mutex
	fails int
	on    bool
}

func (d *sleepyDev) answer() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fails > 0 {
		d.fails--
		return fmt.Errorf("%w: kunde inte ansluta", tuya.ErrUnreachable)
	}
	return nil
}

func (d *sleepyDev) Status(context.Context) (map[string]any, error) {
	if err := d.answer(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return map[string]any{"1": d.on}, nil
}

func (d *sleepyDev) Set(_ context.Context, dps map[string]any) (map[string]any, error) {
	if err := d.answer(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.on = dps["1"].(bool)
	return map[string]any{"1": d.on}, nil
}

func retryRunner(ev *eventLog, out *bytes.Buffer) *Runner {
	return &Runner{
		Controller: &control.Controller{Events: ev},
		Log:        log.New(out, "", 0),
		RetryEvery: 20 * time.Millisecond, RetryFor: 300 * time.Millisecond,
		events: ev.list,
	}
}

func TestRetryLater(t *testing.T) {
	ev := &eventLog{}
	var out bytes.Buffer
	r := retryRunner(ev, &out)
	dev := &sleepyDev{fails: 2}
	m := control.Member{ID: 1, Name: "Kontor", Plug: plugs.New(1, "Kontor", dev)}
	r.RetryLater(context.Background(), []control.Member{m}, plugs.ActionOn, control.Origin{Source: control.SourceSchedule}, "schema 1")
	if !dev.on {
		t.Fatalf("not switched on; log:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Kontor → on (efter") {
		t.Errorf("log:\n%s", out.String())
	}

	// Gives up when it never answers.
	out.Reset()
	dev = &sleepyDev{fails: 1000}
	m.Plug = plugs.New(1, "Kontor", dev)
	r.RetryLater(context.Background(), []control.Member{m}, plugs.ActionOn, control.Origin{Source: control.SourceSchedule}, "schema 1")
	if dev.on || !strings.Contains(out.String(), "ger upp") {
		t.Fatalf("on=%v; log:\n%s", dev.on, out.String())
	}
}

func TestRetryLaterLeavesPlugSwitchedByOthers(t *testing.T) {
	ev := &eventLog{}
	var out bytes.Buffer
	r := retryRunner(ev, &out)
	r.RetryEvery = 50 * time.Millisecond
	dev := &sleepyDev{fails: 1000}
	m := control.Member{ID: 1, Name: "Kontor", Plug: plugs.New(1, "Kontor", dev)}
	_, _ = r.Controller.Run(context.Background(), m.Plug, plugs.ActionOn, control.Origin{Source: control.SourceSchedule}) // the failed schedule

	done := make(chan struct{})
	go func() {
		r.RetryLater(context.Background(), []control.Member{m}, plugs.ActionOn, control.Origin{Source: control.SourceSchedule}, "schema 1")
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	_ = ev.InsertEvent(context.Background(), store.Event{PlugID: 1, Action: "off", Source: "api", Success: true}) // someone switched it off in the app
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("still retrying")
	}
	if !strings.Contains(out.String(), "styrts av något annat") {
		t.Errorf("log:\n%s", out.String())
	}
}

func TestResolvedAction(t *testing.T) {
	on, off := true, false
	if a, ok := resolvedAction(plugs.ActionOn, nil); !ok || a != plugs.ActionOn {
		t.Error("on")
	}
	if a, ok := resolvedAction(plugs.ActionToggle, []control.Result{{OK: false}, {OK: true, On: &off}}); !ok || a != plugs.ActionOff {
		t.Error("toggle that switched off")
	}
	if a, ok := resolvedAction(plugs.ActionToggle, []control.Result{{OK: true, On: &on}}); !ok || a != plugs.ActionOn {
		t.Error("toggle that switched on")
	}
	if _, ok := resolvedAction(plugs.ActionToggle, []control.Result{{OK: false}}); ok {
		t.Error("toggle where nothing answered")
	}
}

// slowCloud blocks until released and counts the syncs.
type slowCloud struct {
	calls   atomic.Int32
	release chan struct{}
}

func (c *slowCloud) Devices(context.Context, string) ([]tuyacloud.Device, error) {
	c.calls.Add(1)
	<-c.release
	return nil, errors.New("test")
}

func TestSyncNowShared(t *testing.T) {
	cloud := &slowCloud{release: make(chan struct{})}
	r := &Runner{Syncer: &plugsync.Syncer{Cloud: cloud}, Log: log.New(&bytes.Buffer{}, "", 0)}

	// The first caller gives up; the sync goes on and the second caller gets its result.
	ctx1, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 2)
	go func() { _, err := r.SyncNow(ctx1); errs <- err }()
	time.Sleep(20 * time.Millisecond)
	go func() { _, err := r.SyncNow(context.Background()); errs <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("first caller: %v", err)
	}
	r.SyncSoon(context.Background()) // a sync is running: nothing new starts
	close(cloud.release)
	if err := <-errs; err == nil || !strings.Contains(err.Error(), "test") {
		t.Fatalf("second caller: %v", err)
	}
	if n := cloud.calls.Load(); n != 1 {
		t.Fatalf("syncs = %d, want 1", n)
	}
	r.SyncSoon(context.Background()) // one just ran: nothing new starts either
	time.Sleep(20 * time.Millisecond)
	if n := cloud.calls.Load(); n != 1 {
		t.Fatalf("syncs after SyncSoon = %d, want 1", n)
	}
}

func TestRetryLaterNewerCommandTakesOver(t *testing.T) {
	ev := &eventLog{}
	var out bytes.Buffer
	r := retryRunner(ev, &out)
	dev := &sleepyDev{fails: 4}
	m := control.Member{ID: 1, Name: "Vitrinskåp", Plug: plugs.New(1, "Vitrinskåp", dev)}
	o := control.Origin{Source: control.SourceAlexa}

	// "on" fails and is retried; then "off" fails too and is retried.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.RetryLater(context.Background(), []control.Member{m}, plugs.ActionOn, o, "Alexa on")
	}()
	time.Sleep(5 * time.Millisecond)
	go func() {
		defer wg.Done()
		r.RetryLater(context.Background(), []control.Member{m}, plugs.ActionOff, o, "Alexa off")
	}()
	wg.Wait()

	if dev.on || !strings.Contains(out.String(), "Alexa on: ett nyare kommando försöker nu med Vitrinskåp") ||
		strings.Contains(out.String(), "Alexa on: Vitrinskåp → on") {
		t.Fatalf("on=%v; log:\n%s", dev.on, out.String())
	}
	if len(r.retryOwner) != 0 {
		t.Errorf("owners left: %v", r.retryOwner)
	}
}
