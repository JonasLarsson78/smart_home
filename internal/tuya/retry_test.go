package tuya

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// flakyProxy drops the first `drop` connections (like a plug that is waking up) and passes
// the rest on to the fake device on port.
func flakyProxy(t *testing.T, port string, drop int32) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if n.Add(1) <= drop {
				c.Close()
				continue
			}
			go func() {
				defer c.Close()
				up, err := net.Dial("tcp", "127.0.0.1:"+port)
				if err != nil {
					return
				}
				defer up.Close()
				go func() { _, _ = io.Copy(up, c) }()
				_, _ = io.Copy(c, up)
			}()
		}
	}()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	return p, &n
}

func TestDeviceRetries(t *testing.T) {
	_, devPort := startFakeDevice(t, "3.3")
	port, conns := flakyProxy(t, devPort, 2)
	d := &Device{ID: testID, Key: testKey, IP: "127.0.0.1", Version: "3.3", port: port, Timeout: time.Second, Retries: 2}
	if _, err := d.Status(context.Background()); err != nil {
		t.Fatalf("third attempt should work: %v", err)
	}
	if conns.Load() != 3 {
		t.Fatalf("connections = %d, want 3", conns.Load())
	}

	// Without retries the first dropped connection is the answer.
	port, _ = flakyProxy(t, devPort, 1)
	d = &Device{ID: testID, Key: testKey, IP: "127.0.0.1", Version: "3.3", port: port, Timeout: time.Second}
	if _, err := d.Status(context.Background()); err == nil {
		t.Fatal("no retries: want an error")
	}
}

func TestDeviceUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close() // nothing listens: connection refused, like a plug that is off the network
	d := &Device{ID: testID, Key: testKey, IP: "127.0.0.1", Version: "3.3", port: port, Timeout: time.Second, Retries: 1}
	start := time.Now()
	_, err = d.Status(context.Background())
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v, want ErrUnreachable", err)
	}
	if time.Since(start) < retryPause(1) {
		t.Fatal("did not wait before retrying")
	}

	// No retry when the deadline leaves no time for one.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := d.Status(ctx); !errors.Is(err, ErrUnreachable) || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

// Encrypted data that happens to start with '{' must still be decrypted (it used to be taken
// for plaintext, failing about 3 % of 3.4 calls).
func TestDecodeCiphertextStartingWithBrace(t *testing.T) {
	key := []byte(testKey)
	for i := 0; i < 100000; i++ {
		pt := []byte(fmt.Sprintf(`{"n":%d,"dps":{"1":true}}`, i))
		ct, err := ecbEncrypt(key, pt, true)
		if err != nil {
			t.Fatal(err)
		}
		if ct[0] != '{' {
			continue
		}
		f := frame{prefix: prefix55AA, body: append(ct, make([]byte, 32)...)}
		got, err := decodeFrame(f, key, 32)
		if err != nil || string(got) != string(pt) {
			t.Fatalf("decodeFrame = %q, %v; want %q", got, err, pt)
		}
		return
	}
	t.Fatal("found no ciphertext starting with '{'")
}
