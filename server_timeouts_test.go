package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestNewHTTPServer_Timeouts(t *testing.T) {
	h := http.NewServeMux()
	srv := newHTTPServer(":0", h)
	if srv.Addr != ":0" {
		t.Errorf("Addr = %q", srv.Addr)
	}
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	// The list stream is server-sent events and uploads can be slow: no
	// whole-request read or write deadline.
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0", srv.WriteTimeout)
	}
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0", srv.ReadTimeout)
	}
	if srv.Handler != h {
		t.Error("Handler is not the one passed in")
	}
}

// serveOnLoopback starts srv on a random loopback port and returns its address.
func serveOnLoopback(t *testing.T, srv *http.Server) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func TestNewHTTPServer_SlowHeadersAreDropped(t *testing.T) {
	srv := newHTTPServer(":0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	srv.ReadHeaderTimeout = 200 * time.Millisecond
	addr := serveOnLoopback(t, srv)

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET / HT")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	// The server may write an error status before closing; either way the
	// connection must end, not wait for the rest of the headers.
	_, err = io.Copy(io.Discard, conn)
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("connection still open after the header timeout")
	}
}

func TestNewHTTPServer_StreamingNotCut(t *testing.T) {
	srv := newHTTPServer(":0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := w.(http.Flusher)
		w.Write([]byte("one\n"))
		f.Flush()
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte("two\n"))
		f.Flush()
	}))
	// Tighten the header timeout below the handler's pause to show it does not
	// bound a response in progress.
	srv.ReadHeaderTimeout = 100 * time.Millisecond
	addr := serveOnLoopback(t, srv)

	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	var got []string
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			got = append(got, strings.TrimSpace(line))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("stream cut: %v (got %v)", err, got)
		}
	}
	if strings.Join(got, ",") != "one,two" {
		t.Errorf("chunks = %v, want [one two]", got)
	}
}
