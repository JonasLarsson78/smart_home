package server

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/jonas/go_api/internal/color"
)

// tlsRecordHandshake is the first byte of every TLS connection (ClientHello).
const tlsRecordHandshake = 0x16

// sniffTimeout is how long we wait for a new connection's first byte.
const sniffTimeout = 10 * time.Second

// SplitTLS lets HTTPS and plain HTTP share one port. It returns two listeners:
// tlsLn yields connections that start a TLS handshake, plainLn everything else
// (typically someone who typed http:// instead of https://).
func SplitTLS(ln net.Listener) (tlsLn, plainLn net.Listener) {
	s := &splitter{
		ln:    ln,
		tls:   make(chan net.Conn),
		plain: make(chan net.Conn),
		done:  make(chan struct{}),
	}
	go s.acceptLoop()
	return &chanListener{s: s, ch: s.tls}, &chanListener{s: s, ch: s.plain}
}

type splitter struct {
	ln         net.Listener
	tls, plain chan net.Conn
	done       chan struct{}
	closeOnce  sync.Once
}

func (s *splitter) acceptLoop() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				s.close()
				return
			}
			time.Sleep(50 * time.Millisecond) // temporary error, e.g. too many open files
			continue
		}
		// Sniff in its own goroutine so a slow client can't block other connections.
		go s.route(c)
	}
}

func (s *splitter) route(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(sniffTimeout))
	br := bufio.NewReader(c)
	first, err := br.Peek(1)
	_ = c.SetReadDeadline(time.Time{})
	if err != nil { // closed or silent (e.g. a browser's unused preconnect)
		c.Close()
		return
	}
	ch := s.plain
	if first[0] == tlsRecordHandshake {
		ch = s.tls
	}
	select {
	case ch <- &peekedConn{Conn: c, r: br}:
	case <-s.done:
		c.Close()
	}
}

func (s *splitter) close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.done)
		err = s.ln.Close()
	})
	return err
}

type chanListener struct {
	s  *splitter
	ch chan net.Conn
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.s.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error   { return l.s.close() }
func (l *chanListener) Addr() net.Addr { return l.s.ln.Addr() }

// peekedConn replays the bytes we already read while sniffing.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// NewRedirect returns a plain-HTTP server that sends every request to the same
// address over https:// (308 keeps the method and body, so POST stays POST).
func NewRedirect(logger *log.Logger) *http.Server {
	return &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			target := "https://" + r.Host + r.URL.RequestURI()
			logger.Printf(" %s", color.Yellow(fmt.Sprintf(
				"Anrop med http:// i stället för https:// – skickades vidare (%s %s)", r.Method, r.URL.Path)))
			http.Redirect(w, r, target, http.StatusPermanentRedirect)
		}),
		ErrorLog:          logger,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       10 * time.Second,
	}
}
