// Package tuya controls Tuya Wi-Fi devices (smart plugs etc.) over the local network,
// without the Tuya cloud. Supports protocol versions 3.3, 3.4 and 3.5.
package tuya

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// ErrUnreachable is wrapped by errors where the device didn't answer at all (no connection,
// or no reply in time) – as opposed to a wrong key or version.
var ErrUnreachable = errors.New("uttaget svarar inte")

// Port is the TCP port Tuya devices listen on.
const Port = "6668"

// SupportedVersions lists the protocol versions this package implements.
var SupportedVersions = []string{"3.3", "3.4", "3.5"}

// Device is a single Tuya device on the local network.
type Device struct {
	ID      string // device id ("gwId")
	Key     string // local key, 16 characters
	IP      string
	Version string        // "3.3", "3.4" or "3.5"
	Timeout time.Duration // per attempt, default 5s
	// Retries is how many extra attempts are made when the device doesn't answer (0 = none).
	// Wi-Fi plugs often miss a connection while they sleep or reconnect to the Wi-Fi.
	Retries int

	// Devices handle very few simultaneous connections, so talk to each one at a time.
	mu sync.Mutex

	port string // overrides Port in tests
}

// Validate checks the configuration.
func (d *Device) Validate() error {
	if d.ID == "" || d.IP == "" {
		return errors.New("id och ip krävs")
	}
	if len(d.Key) != 16 {
		return fmt.Errorf("local key måste vara 16 tecken (är %d)", len(d.Key))
	}
	for _, v := range SupportedVersions {
		if d.Version == v {
			return nil
		}
	}
	return fmt.Errorf("protokollversion %q stöds inte (stöds: %v)", d.Version, SupportedVersions)
}

// Status returns the device's data points ("dps"), e.g. {"1": true, "19": 1234}.
func (d *Device) Status(ctx context.Context) (map[string]any, error) {
	var dps map[string]any
	err := d.do(ctx, func(c *conn) (err error) {
		dps, err = c.query()
		return err
	})
	return dps, err
}

// Set changes data points, e.g. {"1": true} to switch a plug on, and returns the new status.
func (d *Device) Set(ctx context.Context, dps map[string]any) (map[string]any, error) {
	var status map[string]any
	err := d.do(ctx, func(c *conn) (err error) {
		if err := c.control(dps); err != nil {
			return err
		}
		status, err = c.query()
		return err
	})
	return status, err
}

// retryPause is the pause before attempt n+1 (n counted from 1).
func retryPause(n int) time.Duration { return time.Duration(n) * 400 * time.Millisecond }

// do runs fn on a new connection, retrying up to d.Retries times while time is left in ctx.
// Every error is retried: a busy device also just closes the connection. A retried set is
// harmless, since it sets a value rather than flipping it.
func (d *Device) do(ctx context.Context, fn func(*conn) error) error {
	if err := d.Validate(); err != nil {
		return err
	}
	for n := 1; ; n++ {
		err := d.once(ctx, fn)
		if err == nil || n > d.Retries || ctx.Err() != nil {
			return err
		}
		pause := retryPause(n)
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < pause+time.Second {
			return err // no time left for a real attempt
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
	}
}

func (d *Device) once(ctx context.Context, fn func(*conn) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	timeout := d.Timeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var dialer net.Dialer
	nc, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(d.IP, cmpOr(d.port, Port)))
	if err != nil {
		return fmt.Errorf("%w: kunde inte ansluta till %s (%w)", ErrUnreachable, d.IP, err)
	}
	defer nc.Close()
	deadline, _ := ctx.Deadline()
	_ = nc.SetDeadline(deadline)

	c := &conn{nc: nc, r: bufio.NewReader(nc), d: d, key: []byte(d.Key), deadline: deadline}
	if err := c.run(fn); err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("%w i tid på %s (offline, eller fel protokollversion?)", ErrUnreachable, d.IP)
		}
		return err
	}
	return nil
}

// run performs the handshake (3.4/3.5) and fn. Devices typically just close the
// connection when they can't decrypt a message, so EOF is reported as a key problem.
func (c *conn) run(fn func(*conn) error) error {
	err := func() error {
		if c.d.Version != "3.3" {
			if err := c.negotiateSessionKey(); err != nil {
				return err
			}
		}
		return fn(c)
	}()
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return fmt.Errorf("uttaget stängde anslutningen: %w", ErrBadKey)
	}
	return err
}

// conn is one TCP session with a device.
type conn struct {
	nc       net.Conn
	r        *bufio.Reader
	d        *Device
	key      []byte // local key, replaced by the session key for 3.4/3.5
	seq      uint32
	deadline time.Time
}

func (c *conn) send(cmd uint32, payload []byte) error {
	c.seq++
	v := c.d.Version
	withHeader := !noVersionHeader[cmd]

	var msg []byte
	switch v {
	case "3.3":
		enc, err := ecbEncrypt(c.key, payload, true)
		if err != nil {
			return err
		}
		if withHeader {
			enc = append(versionHeader(v), enc...)
		}
		msg = build55AA(c.seq, cmd, enc, nil)
	case "3.4":
		if withHeader {
			payload = append(versionHeader(v), payload...)
		}
		enc, err := ecbEncrypt(c.key, payload, true)
		if err != nil {
			return err
		}
		msg = build55AA(c.seq, cmd, enc, c.key)
	case "3.5":
		if withHeader {
			payload = append(versionHeader(v), payload...)
		}
		var err error
		if msg, err = build6699(c.key, c.seq, cmd, payload); err != nil {
			return err
		}
	}
	_, err := c.nc.Write(msg)
	return err
}

func (c *conn) recv() (uint32, []byte, error) {
	f, err := readFrame(c.r)
	if err != nil {
		return 0, nil, err
	}
	if (f.prefix == prefix6699) != (c.d.Version == "3.5") {
		return 0, nil, fmt.Errorf("uttaget svarade i ett annat format än protokoll %s: %w", c.d.Version, ErrBadKey)
	}
	trailer := 4
	if c.d.Version == "3.4" {
		trailer = 32
	}
	payload, err := decodeFrame(f, c.key, trailer)
	return f.cmd, payload, err
}

// await reads messages until one with any of the given commands arrives.
func (c *conn) await(cmds ...uint32) ([]byte, error) {
	for range 20 {
		cmd, payload, err := c.recv()
		if err != nil {
			return nil, err
		}
		for _, want := range cmds {
			if cmd == want {
				return payload, nil
			}
		}
	}
	return nil, errors.New("tuya: fick inget svar på kommandot")
}

// negotiateSessionKey runs the 3.4/3.5 handshake that derives a per-connection key.
func (c *conn) negotiateSessionKey() error {
	localKey := []byte(c.d.Key)
	localNonce := make([]byte, 16)
	if _, err := rand.Read(localNonce); err != nil {
		return err
	}
	if err := c.send(cmdSessKeyNegStart, localNonce); err != nil {
		return err
	}
	resp, err := c.await(cmdSessKeyNegResp)
	if err != nil {
		return err
	}
	if len(resp) < 48 {
		return ErrBadKey
	}
	resp = resp[len(resp)-48:] // remote nonce (16) + hmac of our nonce (32)
	remoteNonce, mac := resp[:16], resp[16:]
	if !hmac.Equal(mac, hmacSHA256(localKey, localNonce)) {
		return ErrBadKey
	}
	if err := c.send(cmdSessKeyNegFinish, hmacSHA256(localKey, remoteNonce)); err != nil {
		return err
	}

	x := make([]byte, 16)
	for i := range x {
		x[i] = localNonce[i] ^ remoteNonce[i]
	}
	var sessionKey []byte
	if c.d.Version == "3.4" {
		sessionKey, err = ecbEncrypt(localKey, x, false)
	} else {
		var ct []byte
		ct, err = gcmSeal(localKey, localNonce[:12], x, nil)
		if err == nil {
			sessionKey = ct[:16]
		}
	}
	if err != nil {
		return err
	}
	c.key = sessionKey
	return nil
}

func (c *conn) query() (map[string]any, error) {
	var cmd uint32
	var payload []byte
	if c.d.Version == "3.3" {
		cmd = cmdDPQuery
		payload, _ = json.Marshal(map[string]string{
			"gwId": c.d.ID, "devId": c.d.ID, "uid": c.d.ID, "t": strconv.FormatInt(time.Now().Unix(), 10),
		})
	} else {
		cmd, payload = cmdDPQueryNew, []byte("{}")
	}
	if err := c.send(cmd, payload); err != nil {
		return nil, err
	}

	// The answer is a query response; status pushes (cmd 8) may arrive first, e.g. right
	// after a control command. Merge those in case the device only answers with pushes.
	merged := map[string]any{}
	for range 20 {
		rcmd, data, err := c.recv()
		if err != nil {
			if len(merged) > 0 {
				return merged, nil
			}
			return nil, err
		}
		switch rcmd {
		case cmdDPQuery, cmdDPQueryNew:
			dps, err := parseDPS(data)
			if err != nil {
				return nil, err
			}
			for k, v := range dps {
				merged[k] = v
			}
			return merged, nil
		case cmdStatus:
			if dps, err := parseDPS(data); err == nil {
				for k, v := range dps {
					merged[k] = v
				}
				// Don't wait the full timeout if no proper query response follows.
				_ = c.nc.SetReadDeadline(minTime(c.deadline, time.Now().Add(time.Second)))
			}
		}
	}
	return merged, nil
}

func (c *conn) control(dps map[string]any) error {
	now := time.Now().Unix()
	var cmd uint32
	var body any
	if c.d.Version == "3.3" {
		cmd = cmdControl
		body = map[string]any{"devId": c.d.ID, "uid": c.d.ID, "t": strconv.FormatInt(now, 10), "dps": dps}
	} else {
		cmd = cmdControlNew
		body = map[string]any{"protocol": 5, "t": now, "data": map[string]any{"dps": dps}}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if err := c.send(cmd, payload); err != nil {
		return err
	}
	_, err = c.await(cmd, cmdStatus)
	return err
}

func parseDPS(data []byte) (map[string]any, error) {
	var msg struct {
		DPS  map[string]any `json:"dps"`
		Data struct {
			DPS map[string]any `json:"dps"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, fmt.Errorf("oväntat svar från uttaget: %q", truncate(data, 80))
	}
	if msg.DPS != nil {
		return msg.DPS, nil
	}
	if msg.Data.DPS != nil {
		return msg.Data.DPS, nil
	}
	return nil, fmt.Errorf("svaret från uttaget saknar dps: %q", truncate(data, 80))
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

func minTime(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// DetectVersion finds the protocol version by trying each supported version in turn
// (3.3 first, the most common). A plug that doesn't answer at all gets two more chances,
// since Wi-Fi plugs in power-save mode sometimes ignore connections for a few seconds.
func DetectVersion(ctx context.Context, id, key, ip string) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		unreachable := true
		for _, v := range []string{"3.3", "3.4", "3.5"} {
			d := &Device{ID: id, Key: key, IP: ip, Version: v, Timeout: 4 * time.Second}
			_, err := d.Status(ctx)
			if err == nil {
				return v, nil
			}
			lastErr = err
			var opErr *net.OpError
			if !errors.As(err, &opErr) || opErr.Op != "dial" {
				unreachable = false // it answered, just not with this version/key
			}
			if ctx.Err() != nil {
				break
			}
		}
		if !unreachable || ctx.Err() != nil {
			break
		}
	}
	return "", fmt.Errorf("kunde inte prata med uttaget på %s med någon protokollversion: %w", ip, lastErr)
}
