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
		found []netip.Addr
		wg    sync.WaitGroup
		sem   = make(chan struct{}, 128)
	)
	d := net.Dialer{Timeout: 2500 * time.Millisecond}
	for _, ip := range hosts {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			// Wi-Fi plugs in power-save mode often miss a connection attempt or two.
			for try := 0; try < 3 && ctx.Err() == nil; try++ {
				c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), Port))
				if err == nil {
					c.Close()
					mu.Lock()
					found = append(found, ip)
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	slices.SortFunc(found, func(a, b netip.Addr) int { return a.Compare(b) })
	return found, ctx.Err()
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
