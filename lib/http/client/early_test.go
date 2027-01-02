package httpclient

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
)

// openTestPort opens a port where requests wait for as long as wait.
func openTestPort(t *testing.T, wait time.Duration) (*EarlyPort, *net.TCPAddr) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	_ = listener.Close()
	port, err := OpenEarlyPort("127.0.0.1", address.Port)
	if err != nil {
		t.Fatal(err)
	}
	port.wait = wait
	t.Cleanup(func() { _ = port.Close() })
	return port, address
}

// testClient returns a proxy that needs no router until it dials.
func testClient(port int) *HTTPClient {
	h := &HTTPClient{Config: DefaultHTTPClientConfig(), Outproxy: &Outproxy{}, Book: addressbook.New("")}
	h.TunnelConfig = i2pconv.TunnelConfig{Name: "early", Type: "httpclient", Interface: "127.0.0.1", Port: port}
	return h
}

func ask(t *testing.T, address *net.TCPAddr, method, accept string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+address.String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", accept)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// TestEarlyRequestsWait verifies that many requests from before the start get
// their answer from the proxy.
func TestEarlyRequestsWait(t *testing.T) {
	port, address := openTestPort(t, time.Minute)
	const count = 200
	answers := make(chan error, count)
	for range count {
		conn, err := net.Dial("tcp", address.String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		go func() {
			_, err := io.ReadFull(conn, make([]byte, 1))
			answers <- err
		}()
	}
	select {
	case err := <-answers:
		t.Fatalf("got an answer before the start: %v", err)
	default:
	}

	h := testClient(address.Port)
	h.UseEarlyPort(port)
	done := make(chan error, 1)
	go func() { done <- h.Start() }()
	for range count {
		select {
		case err := <-answers:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Minute):
			t.Fatal("no answer after the start")
		}
	}
	if err := h.Stop(); err != nil {
		t.Error(err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if conn, err := net.Dial("tcp", address.String()); err == nil {
		_ = conn.Close()
		t.Error("the port is still open after the stop")
	}
}

// TestStillStarting verifies what a request gets that waited too long.
func TestStillStarting(t *testing.T) {
	_, address := openTestPort(t, time.Millisecond)
	const browser = "text/html,application/xhtml+xml,*/*;q=0.8"
	for _, test := range []struct {
		method, accept, kind, refresh string
	}{
		{http.MethodGet, browser, "text/html", "1"},
		{http.MethodPost, browser, "text/html", ""}, // loading it again would lose the form
		{http.MethodGet, "image/png,*/*", "text/plain", ""},
	} {
		resp, body := ask(t, address, test.method, test.accept)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s %s: got status %s", test.method, test.accept, resp.Status)
		}
		if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, test.kind) {
			t.Errorf("%s %s: got type %q", test.method, test.accept, got)
		}
		if got := resp.Header.Get("Refresh"); got != test.refresh {
			t.Errorf("%s %s: got refresh %q", test.method, test.accept, got)
		}
		if resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(body, "starting") {
			t.Errorf("%s %s: got %v %q", test.method, test.accept, resp.Header, body)
		}
	}
}

// TestEarlyConnectWaits verifies that HTTPS requests wait for the proxy, however
// long the router takes.
func TestEarlyConnectWaits(t *testing.T) {
	port, address := openTestPort(t, time.Millisecond)
	conn, err := net.Dial("tcp", address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "CONNECT site.i2p:443 HTTP/1.1\r\nHost: site.i2p:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %d bytes and %v before the start", n, err)
	}
	port.start(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	_ = conn.SetReadDeadline(time.Now().Add(time.Minute))
	answer := make([]byte, 12)
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != "HTTP/1.1 200" {
		t.Errorf("got %q and %v after the start", answer, err)
	}
}

// TestStopBeforeStart verifies that Stop ends requests that still wait.
func TestStopBeforeStart(t *testing.T) {
	port, address := openTestPort(t, time.Hour)
	h := testClient(address.Port)
	h.UseEarlyPort(port)
	conn, err := net.Dial("tcp", address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: a.i2p\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := h.Stop(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Minute))
	if _, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error("the request still waits after the stop")
	}
}

// TestPortTaken verifies that the status tells why there is no proxy, and that
// a second try works once the port is free.
func TestPortTaken(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := other.Addr().(*net.TCPAddr)
	h := testClient(address.Port)
	if err := h.Start(); err == nil {
		t.Fatal("started on a port that is taken")
	}
	if h.Status() != i2ptunnel.I2PTunnelStatusFailed || h.Error() == nil {
		t.Errorf("got status %v, error %v", h.Status(), h.Error())
	}

	_ = other.Close()
	done := make(chan error, 1)
	go func() { done <- h.Start() }()
	ask(t, waitForPort(t, address), http.MethodGet, "")
	if err := h.Stop(); err != nil {
		t.Error(err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func waitForPort(t *testing.T, address *net.TCPAddr) *net.TCPAddr {
	t.Helper()
	for range 3000 {
		if conn, err := net.Dial("tcp", address.String()); err == nil {
			_ = conn.Close()
			return address
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the port did not open")
	return nil
}
