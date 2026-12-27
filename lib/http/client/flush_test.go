package httpclient

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

func newFlushTestProxy(t *testing.T) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(flushHandler(goproxy.NewProxyHttpServer()))
	t.Cleanup(proxy.Close)
	return proxy
}

// TestFlushHandlerSendsPartsAsTheyArrive verifies that the browser gets the
// first part of a page while the site still works on the rest.
func TestFlushHandlerSendsPartsAsTheyArrive(t *testing.T) {
	received := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		select {
		case <-received:
			io.WriteString(w, "second")
		case <-time.After(5 * time.Second):
		}
	}))
	defer site.Close()

	proxyURL, _ := url.Parse(newFlushTestProxy(t).URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := client.Get(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	first := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	close(received)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(first) + string(rest); got != "firstsecond" {
		t.Errorf("got %q, want the first part before the second one was sent", got)
	}
}

// TestFlushHandlerConnect verifies that CONNECT can still take over the connection.
func TestFlushHandlerConnect(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello")
	}))
	defer site.Close()
	siteAddr := site.Listener.Addr().String()

	conn, err := net.Dial("tcp", newFlushTestProxy(t).Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)

	io.WriteString(conn, "CONNECT "+siteAddr+" HTTP/1.1\r\nHost: "+siteAddr+"\r\n\r\n")
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: got status %d", resp.StatusCode)
	}

	io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+siteAddr+"\r\n\r\n")
	resp, err = http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); string(body) != "hello" {
		t.Errorf("got %q through the tunnel", body)
	}
}
