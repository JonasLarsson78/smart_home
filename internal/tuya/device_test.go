package tuya

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

const (
	testID  = "bf0123456789abcdefgh"
	testKey = "0123456789abcdef" // gitleaks:allow (dummy test key)
)

// fakeDevice plays the device side of the protocol so the client can be tested without hardware.
type fakeDevice struct {
	t       *testing.T
	version string
	key     string

	mu  sync.Mutex
	dps map[string]any
}

func startFakeDevice(t *testing.T, version string) (*fakeDevice, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	fd := &fakeDevice{t: t, version: version, key: testKey,
		dps: map[string]any{"1": false, "18": 120.0, "19": 235.0, "20": 2301.0}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go fd.serve(c)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return fd, port
}

func (fd *fakeDevice) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	localKey := []byte(fd.key)
	key := localKey
	var clientNonce, deviceNonce []byte
	trailer := 4
	if fd.version == "3.4" {
		trailer = 32
	}

	reply := func(cmd uint32, pt []byte, header bool) {
		vh := versionHeader(fd.version)
		retcode := []byte{0, 0, 0, 0}
		var msg []byte
		switch fd.version {
		case "3.3":
			var enc []byte
			if len(pt) > 0 {
				enc, _ = ecbEncrypt(key, pt, true)
			}
			if header {
				msg = build55AA(1, cmd, append(vh, enc...), nil) // pushes: no retcode
			} else {
				msg = build55AA(1, cmd, append(retcode, enc...), nil)
			}
		case "3.4":
			payload := retcode
			if len(pt) > 0 {
				if header {
					pt = append(vh, pt...)
				}
				enc, _ := ecbEncrypt(key, pt, true)
				payload = append(payload, enc...)
			}
			msg = build55AA(1, cmd, payload, key)
		case "3.5":
			if header {
				pt = append(vh, pt...)
			}
			msg, _ = build6699(key, 1, cmd, append(retcode, pt...))
		}
		c.Write(msg)
	}

	for {
		f, err := readFrame(r)
		if err != nil {
			return
		}
		pt, err := decodeFrame(f, key, trailer)
		if err != nil {
			return // wrong key: a real device just drops the connection
		}
		switch f.cmd {
		case cmdSessKeyNegStart:
			clientNonce = pt
			deviceNonce = make([]byte, 16)
			rand.Read(deviceNonce)
			reply(cmdSessKeyNegResp, append(append([]byte{}, deviceNonce...), hmacSHA256(localKey, clientNonce)...), false)
		case cmdSessKeyNegFinish:
			if !bytes.Equal(pt, hmacSHA256(localKey, deviceNonce)) {
				fd.t.Error("fake device: bad session finish hmac")
				return
			}
			x := make([]byte, 16)
			for i := range x {
				x[i] = clientNonce[i] ^ deviceNonce[i]
			}
			if fd.version == "3.4" {
				key, _ = ecbEncrypt(localKey, x, false)
			} else {
				ct, _ := gcmSeal(localKey, clientNonce[:12], x, nil)
				key = ct[:16]
			}
		case cmdDPQuery, cmdDPQueryNew:
			fd.mu.Lock()
			var body []byte
			if f.cmd == cmdDPQueryNew {
				body, _ = json.Marshal(map[string]any{"protocol": 4, "data": map[string]any{"dps": fd.dps}})
			} else {
				body, _ = json.Marshal(map[string]any{"devId": testID, "dps": fd.dps})
			}
			fd.mu.Unlock()
			reply(f.cmd, body, false)
		case cmdControl, cmdControlNew:
			var msg struct {
				DPS  map[string]any `json:"dps"`
				Data struct {
					DPS map[string]any `json:"dps"`
				} `json:"data"`
			}
			if err := json.Unmarshal(pt, &msg); err != nil {
				fd.t.Errorf("fake device: bad control payload %q", pt)
				return
			}
			changes := msg.DPS
			if changes == nil {
				changes = msg.Data.DPS
			}
			fd.mu.Lock()
			for k, v := range changes {
				fd.dps[k] = v
			}
			fd.mu.Unlock()
			reply(f.cmd, nil, false)                                // ack
			push, _ := json.Marshal(map[string]any{"dps": changes}) // partial status push
			reply(cmdStatus, push, true)
		}
	}
}

func TestDeviceProtocols(t *testing.T) {
	for _, v := range SupportedVersions {
		t.Run(v, func(t *testing.T) {
			fd, port := startFakeDevice(t, v)
			d := &Device{ID: testID, Key: testKey, IP: "127.0.0.1", Version: v, port: port, Timeout: 2 * time.Second}
			ctx := context.Background()

			dps, err := d.Status(ctx)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if dps["1"] != false || dps["19"] != 235.0 {
				t.Fatalf("Status dps = %v", dps)
			}

			dps, err = d.Set(ctx, map[string]any{"1": true})
			if err != nil {
				t.Fatalf("Set: %v", err)
			}
			if dps["1"] != true || dps["20"] != 2301.0 {
				t.Fatalf("Set returned dps = %v, want full status with 1=true", dps)
			}
			fd.mu.Lock()
			on := fd.dps["1"]
			fd.mu.Unlock()
			if on != true {
				t.Fatal("device was not switched on")
			}
		})
	}
}

func TestDeviceWrongKey(t *testing.T) {
	for _, v := range SupportedVersions {
		t.Run(v, func(t *testing.T) {
			_, port := startFakeDevice(t, v)
			d := &Device{ID: testID, Key: "fedcba9876543210", IP: "127.0.0.1", Version: v, port: port, Timeout: time.Second} // gitleaks:allow (dummy test key)
			if _, err := d.Status(context.Background()); !errors.Is(err, ErrBadKey) {
				t.Fatalf("err = %v, want ErrBadKey", err)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	bad := []*Device{
		{ID: testID, Key: "short", IP: "1.2.3.4", Version: "3.3"},
		{ID: testID, Key: testKey, IP: "1.2.3.4", Version: "3.1"},
		{ID: testID, Key: testKey, Version: "3.3"},
	}
	for _, d := range bad {
		if d.Validate() == nil {
			t.Errorf("Validate(key=%q ip=%q version=%q) = nil, want error", d.Key, d.IP, d.Version)
		}
	}
}

func TestDecodeBroadcast(t *testing.T) {
	info := []byte(`{"ip":"192.168.1.50","gwId":"` + testID + `","version":"3.4"}`)

	enc, _ := ecbEncrypt(udpKey, info, true)
	ecbPkt := build55AA(0, 0x13, append([]byte{0, 0, 0, 0}, enc...), nil)
	gcmPkt, _ := build6699(udpKey, 0, 0x13, append([]byte{0, 0, 0, 0}, info...))
	plainPkt := build55AA(0, 0x13, append([]byte{0, 0, 0, 0}, info...), nil)

	for name, pkt := range map[string][]byte{"6667 ecb": ecbPkt, "7000 gcm": gcmPkt, "6666 plain": plainPkt} {
		dev, ok := decodeBroadcast(pkt)
		if !ok || dev.ID != testID || dev.IP != "192.168.1.50" || dev.Version != "3.4" {
			t.Errorf("%s: got %+v ok=%v", name, dev, ok)
		}
	}
}

func TestDetectVersion(t *testing.T) {
	for _, v := range SupportedVersions {
		_, port := startFakeDevice(t, v)
		// DetectVersion uses the real port, so exercise the same loop through Device directly.
		found := ""
		for _, try := range []string{"3.4", "3.5", "3.3"} {
			d := &Device{ID: testID, Key: testKey, IP: "127.0.0.1", Version: try, port: port, Timeout: 500 * time.Millisecond}
			if _, err := d.Status(context.Background()); err == nil {
				found = try
				break
			}
		}
		if found != v {
			t.Errorf("device %s detected as %q", v, found)
		}
	}
}
