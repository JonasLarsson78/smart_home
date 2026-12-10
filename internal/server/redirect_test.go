package server

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSplitTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	tlsLn, plainLn := SplitTLS(ln)

	var logs strings.Builder
	redirect := NewRedirect(log.New(&logs, "", 0))
	go redirect.Serve(plainLn)
	defer redirect.Close()

	// HTTPS side: httptest supplies a self-signed certificate and a client that trusts it.
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "secure")
	}))
	ts.Listener.Close()
	ts.Listener = tlsLn
	ts.StartTLS()
	defer ts.Close()

	// HTTPS still works on the shared port.
	resp, err := ts.Client().Get("https://" + addr + "/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "secure" {
		t.Fatalf("https body = %q", body)
	}

	// Plain HTTP → 308 to https on the same host:port, path and query kept.
	noFollow := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err = noFollow.Post("http://"+addr+"/plugs/1/on?x=1", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("status = %d, want 308", resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), "https://"+addr+"/plugs/1/on?x=1"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
	if !strings.Contains(logs.String(), "skickades vidare (POST /plugs/1/on)") {
		t.Errorf("log = %q", logs.String())
	}
	if strings.Contains(logs.String(), "handshake") {
		t.Errorf("unexpected TLS error in log: %q", logs.String())
	}
}
