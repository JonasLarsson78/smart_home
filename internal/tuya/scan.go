package tuya

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// MaxScanHosts caps how many addresses Scan will try in total.
const MaxScanHosts = 4096

// Scan rounds: Wi-Fi plugs in power-save mode can ignore connections for several seconds,
// so addresses that don't answer are tried again in a few rounds with a pause in between.
const (
	scanRounds  = 4
	scanTimeout = 2500 * time.Millisecond
	scanPause   = 2 * time.Second
)

// Scan returns the addresses in the given networks that accept TCP connections on the
// Tuya port. Unlike Discover it doesn't rely on UDP broadcasts, which firewalls and
// Docker's bridge network often block.
func Scan(ctx context.Context, nets []netip.Prefix) ([]netip.Addr, error) {
	hosts, err := hostsIn(nets)
	if err != nil {
		return nil, err
	}
	var (
		mu    sync.Mutex
		found = map[netip.Addr]bool{}
	)
	d := net.Dialer{Timeout: scanTimeout}
	for round := 0; round < scanRounds && ctx.Err() == nil; round++ {
		if round > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(scanPause):
			}
		}
		var wg sync.WaitGroup
		sem := make(chan struct{}, 128)
		for _, ip := range hosts {
			mu.Lock()
			done := found[ip]
			mu.Unlock()
			if done {
				continue
			}
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				if c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), Port)); err == nil {
					c.Close()
					mu.Lock()
					found[ip] = true
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}
	out := make([]netip.Addr, 0, len(found))
	for ip := range found {
		out = append(out, ip)
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return out, ctx.Err()
}

func hostsIn(nets []netip.Prefix) ([]netip.Addr, error) {
	seen := map[netip.Addr]bool{}
	var hosts []netip.Addr
	for _, p := range nets {
		p = p.Masked()
		if !p.Addr().Is4() {
			continue
		}
		if p.Bits() < 20 {
			return nil, errors.New("nätet " + p.String() + " är för stort att söka igenom (max /20)")
		}
		for ip := p.Addr().Next(); p.Contains(ip); ip = ip.Next() {
			if !p.Contains(ip.Next()) { // skip the broadcast address
				break
			}
			if !seen[ip] {
				seen[ip] = true
				hosts = append(hosts, ip)
			}
		}
		if len(hosts) > MaxScanHosts {
			return nil, errors.New("för många adresser att söka igenom")
		}
	}
	return hosts, nil
}
