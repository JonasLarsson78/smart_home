package jobs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/govee"
	"github.com/jonas/go_api/internal/store"
)

// LightLister lists the devices in the Govee account (the govee client).
type LightLister interface {
	Devices(ctx context.Context) ([]govee.Device, error)
}

// LightStore is what the light sync needs from the store.
type LightStore interface {
	ListLights(ctx context.Context) ([]store.Light, error)
	UpsertLight(ctx context.Context, x store.Light) error
}

// LightSync keeps the lights table in step with the Govee account: lights added in the Govee
// Home app show up by themselves, and renames in the app are followed unless the light was
// renamed via the API.
type LightSync struct {
	Govee LightLister
	Store LightStore
	Log   *log.Logger

	mu      sync.Mutex
	lastErr string // logged only when it changes
}

// LightReport is the outcome of a light sync.
type LightReport struct {
	Lights  int           `json:"lights"`            // lights in the Govee account
	Added   []store.Light `json:"added,omitempty"`   // new in the database
	Renamed []LightRename `json:"renamed,omitempty"` // took a new name from the app
	Skipped []string      `json:"skipped,omitempty"` // devices that can't be switched on and off
}

// LightRename is a light that took a new name from the Govee app.
type LightRename struct {
	ID   int    `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
}

// Sync fetches the lights from Govee and saves new and renamed ones.
func (s *LightSync) Sync(ctx context.Context) (LightReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rep, err := s.sync(ctx)
	msg := ""
	if err != nil {
		msg = "Synk mot Govee misslyckades: " + err.Error()
	}
	if s.Log != nil {
		for _, x := range rep.Added {
			s.Log.Printf(" Ny lampa från Govee-appen: %s (%s)", x.Name, x.SKU)
		}
		for _, rn := range rep.Renamed {
			s.Log.Printf(" Lampa %d bytte namn i Govee-appen: %s → %s", rn.ID, rn.From, rn.To)
		}
		if msg != s.lastErr && msg != "" {
			s.Log.Printf(" %s", msg)
		}
	}
	s.lastErr = msg
	return rep, err
}

func (s *LightSync) sync(ctx context.Context) (LightReport, error) {
	var rep LightReport
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	devices, err := s.Govee.Devices(ctx)
	if err != nil {
		return rep, err
	}
	existing, err := s.Store.ListLights(ctx)
	if err != nil {
		return rep, err
	}
	known := map[string]store.Light{}
	for _, x := range existing {
		known[x.Device] = x
	}
	for _, d := range devices {
		if !d.Has(govee.TypeOnOff, govee.InstPower) {
			rep.Skipped = append(rep.Skipped, d.Name)
			continue
		}
		rep.Lights++
		x, isKnown := known[d.Device]
		if isKnown && x.AppName == d.Name && x.SKU == d.SKU {
			continue
		}
		rename := isKnown && (x.AppName == "" || x.Name == x.AppName) && x.Name != d.Name
		nx := store.Light{Name: d.Name, Device: d.Device, SKU: d.SKU}
		err := s.Store.UpsertLight(ctx, nx)
		if errors.Is(err, store.ErrDuplicate) {
			if isKnown { // the new app name is taken: keep the old name
				err, rename = nil, false
			} else {
				nx.Name, nx.AppName = fmt.Sprintf("%s (%s)", d.Name, tail(d.Device, 5)), d.Name
				err = s.Store.UpsertLight(ctx, nx)
			}
		}
		if err != nil {
			return rep, fmt.Errorf("kunde inte spara lampan %s: %w", d.Name, err)
		}
		switch {
		case !isKnown:
			rep.Added = append(rep.Added, nx)
		case rename:
			rep.Renamed = append(rep.Renamed, LightRename{ID: x.ID, From: x.Name, To: d.Name})
		}
	}
	return rep, nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
