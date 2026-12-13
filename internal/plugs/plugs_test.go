package plugs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonas/go_api/internal/tuya"
)

func TestSetSkipsPlugsWithoutIPQuietly(t *testing.T) {
	var r Registry
	errs := r.Set([]Config{
		{ID: 1, Name: "Kontor", DeviceID: "dev1", Key: "0123456789abcdef", IP: "10.0.0.80", Version: "3.3"}, // gitleaks:allow (dummy test key)
		{ID: 2, Name: "Ny från appen", DeviceID: "dev2", Key: "0123456789abcdef", IP: "", Version: "3.3"},   // gitleaks:allow (dummy test key)
		{ID: 3, Name: "Trasig", DeviceID: "dev3", Key: "0123456789abcdef", IP: "10.0.0.81", Version: "9.9"}, // gitleaks:allow (dummy test key)
	})
	if len(r.List()) != 1 || r.List()[0].Name != "Kontor" {
		t.Fatalf("list = %+v", r.List())
	}
	if len(errs) != 1 { // only the bad version is an error; the missing IP is not
		t.Errorf("errs = %v", errs)
	}
}

type flakyDev struct {
	mu   sync.Mutex
	down bool
}

func (f *flakyDev) err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return fmt.Errorf("%w: kunde inte ansluta", tuya.ErrUnreachable)
	}
	return nil
}

func (f *flakyDev) Status(context.Context) (map[string]any, error) {
	return map[string]any{"1": true}, f.err()
}

func (f *flakyDev) Set(_ context.Context, dps map[string]any) (map[string]any, error) {
	return dps, f.err()
}

func TestOffline(t *testing.T) {
	dev := &flakyDev{}
	calls := make(chan string, 4)
	r := &Registry{OnOffline: func(p *Plug) { calls <- p.Name }}
	p := New(1, "Kontor", dev)
	r.Add(p)
	ctx := context.Background()

	if _, err := p.Status(ctx); err != nil || p.OfflineSince() != nil {
		t.Fatalf("online: %v, since %v", err, p.OfflineSince())
	}

	dev.mu.Lock()
	dev.down = true
	dev.mu.Unlock()
	_, err := p.SetOn(ctx, true)
	var oe *OfflineError
	if !errors.As(err, &oe) || !errors.Is(err, tuya.ErrUnreachable) || p.OfflineSince() == nil {
		t.Fatalf("offline: %v, since %v", err, p.OfflineSince())
	}
	if !strings.Contains(err.Error(), "offline sedan") {
		t.Errorf("message = %q", err)
	}
	first := *p.OfflineSince()
	select {
	case name := <-calls:
		if name != "Kontor" {
			t.Fatalf("hook got %q", name)
		}
	case <-time.After(time.Second):
		t.Fatal("OnOffline not called")
	}

	// Still offline: same time, and the hook isn't called again.
	_, _ = p.Status(ctx)
	if !p.OfflineSince().Equal(first) {
		t.Fatal("offline time changed")
	}
	select {
	case <-calls:
		t.Fatal("OnOffline called twice")
	case <-time.After(50 * time.Millisecond):
	}

	// An answer brings it back.
	dev.mu.Lock()
	dev.down = false
	dev.mu.Unlock()
	if _, err := p.Status(ctx); err != nil || p.OfflineSince() != nil {
		t.Fatalf("back: %v, since %v", err, p.OfflineSince())
	}
}

// deadlineDev records the deadline it was called with.
type deadlineDev struct {
	flakyDev
	left time.Duration
}

func (d *deadlineDev) Status(ctx context.Context) (map[string]any, error) {
	d.left = 0
	if dl, ok := ctx.Deadline(); ok {
		d.left = time.Until(dl)
	}
	return d.flakyDev.Status(ctx)
}

func TestOfflineInApp(t *testing.T) {
	dev := &deadlineDev{flakyDev: flakyDev{down: true}}
	var r Registry
	p := New(1, "Sovrum", dev)
	p.cfg.DeviceID = "dev1"
	r.Add(p)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	// Not known to be offline in the app: the caller's full time.
	_, err := p.Status(ctx)
	if dev.left < 10*time.Second || strings.Contains(err.Error(), "Tuya-appen") {
		t.Fatalf("left %v, err %v", dev.left, err)
	}

	r.SetCloudOnline(map[string]bool{"dev1": false, "other": true})
	if !p.OfflineInApp() {
		t.Fatal("not marked offline in app")
	}
	_, err = p.Status(ctx)
	var oe *OfflineError
	if dev.left > quickTimeout || !errors.As(err, &oe) || !oe.InApp || !strings.Contains(err.Error(), "även i Tuya-appen") {
		t.Fatalf("left %v, err %v", dev.left, err)
	}

	// It answers again: back to normal, whatever the cloud said last.
	dev.mu.Lock()
	dev.down = false
	dev.mu.Unlock()
	if _, err := p.Status(ctx); err != nil || p.OfflineInApp() || p.OfflineSince() != nil {
		t.Fatalf("back: %v, in app %v", err, p.OfflineInApp())
	}
}
