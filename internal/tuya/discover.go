package tuya

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"net"
	"sync"
)

// Devices broadcast their presence on these UDP ports:
// 6666 plaintext (3.1), 6667 AES-ECB (3.3/3.4), 7000 AES-GCM (3.5).
var discoveryPorts = []int{6666, 6667, 7000}

// The well-known key Tuya devices use to encrypt discovery broadcasts.
var udpKey = func() []byte { k := md5.Sum([]byte("yGAdlopoPVldABfn")); return k[:] }()

// Found is a device seen on the network.
type Found struct {
	ID      string `json:"gwId"`
	IP      string `json:"ip"`
	Version string `json:"version"`
}

// Discover listens for device broadcasts until ctx is done. onFound is called once per device.
// It returns an error only if none of the discovery ports could be opened.
func Discover(ctx context.Context, onFound func(Found)) error {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		seen    = map[string]bool{}
		opened  int
		lastErr error
	)
	for _, port := range discoveryPorts {
		pc, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
		if err != nil {
			lastErr = err
			continue
		}
		opened++
		go func() { <-ctx.Done(); pc.Close() }()

		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 4096)
			for {
				n, _, err := pc.ReadFromUDP(buf)
				if err != nil {
					return // closed
				}
				dev, ok := decodeBroadcast(buf[:n])
				if !ok || dev.ID == "" {
					continue
				}
				mu.Lock()
				isNew := !seen[dev.ID]
				seen[dev.ID] = true
				mu.Unlock()
				if isNew {
					onFound(dev)
				}
			}
		}()
	}
	if opened == 0 {
		return lastErr
	}
	wg.Wait()
	return nil
}

func decodeBroadcast(pkt []byte) (Found, bool) {
	f, err := readFrame(bufio.NewReader(bytes.NewReader(pkt)))
	if err != nil {
		return Found{}, false
	}
	var payload []byte
	if f.prefix == prefix6699 {
		payload, err = decodeFrame(f, udpKey, 0)
	} else if payload, err = decodeFrame(f, nil, 4); err == nil && len(payload) > 0 && payload[0] != '{' {
		payload, err = decodeFrame(f, udpKey, 4)
	}
	if err != nil {
		return Found{}, false
	}
	var dev Found
	if json.Unmarshal(payload, &dev) != nil {
		return Found{}, false
	}
	return dev, true
}
