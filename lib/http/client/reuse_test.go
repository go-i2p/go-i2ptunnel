package httpclient

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

// serveLikeJava answers requests on conn as a Java I2P server tunnel does: it
// compresses the whole body, chunks included, and keeps the connection open only
// if the client accepts x-i2p-gzip and the page has a length or chunks.
func serveLikeJava(t *testing.T, conn net.Conn, page string) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		body, header := page, "HTTP/1.1 200 OK\r\nX-Long: "+strings.Repeat("a", 4078)+"\r\n"
		keep := strings.Contains(req.Header.Get("X-Accept-Encoding"), "x-i2p-gzip")
		encoded := keep
		switch req.URL.Path {
		case "/length":
			header += fmt.Sprintf("Content-Length: %d\r\n", len(page))
		case "/chunked":
			header += "Transfer-Encoding: chunked\r\n"
			body = fmt.Sprintf("5\r\n%s\r\n%x\r\n%s\r\n0\r\n\r\n", page[:5], len(page)-5, page[5:])
		case "/small":
			body, encoded = "HTTP/1.1 200 OK", false
			header = "HTTP/1.1 103 Early Hints\r\n\r\n" + header + fmt.Sprintf("Content-Length: %d\r\n", len(body))
		case "/unknown":
			keep = false
		}
		if !keep {
			header += "Connection: close\r\n"
		}
		if encoded {
			header += "Content-Encoding: x-i2p-gzip\r\n"
			body = string(compress(t, body))
		}
		if req.Method == http.MethodHead {
			body = ""
			if encoded {
				body = string(compress(t, ""))
			}
		}
		if _, err := io.WriteString(conn, header+"\r\n"+body); err != nil || !keep {
			return
		}
	}
}

// TestReuseConnections verifies that pages from Java I2P server tunnels arrive
// complete and that they need only one connection.
func TestReuseConnections(t *testing.T) {
	page := strings.Repeat("I2P page ", 10000)
	site, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	var connections atomic.Int32
	go func() {
		for {
			conn, err := site.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go serveLikeJava(t, conn, page)
		}
	}()

	proxy := goproxy.NewProxyHttpServer()
	proxy.Tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, site.Addr().String())
	}
	DecompressResponses(proxy)
	server := httptest.NewServer(flushHandler(proxy))
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}, Timeout: 5 * time.Second}

	for _, test := range []struct{ method, path, want string }{
		{http.MethodGet, "/length", page},
		{http.MethodGet, "/chunked", page},
		{http.MethodGet, "/small", "HTTP/1.1 200 OK"},
		{http.MethodHead, "/length", ""},
		{http.MethodGet, "/chunked", page},
		{http.MethodGet, "/unknown", page},
	} {
		req, _ := http.NewRequest(test.method, "http://example.i2p"+test.path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", test.method, test.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != test.want {
			t.Errorf("%s %s: got %d bytes and error %v, want %d bytes", test.method, test.path, len(body), err, len(test.want))
		}
		if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
			t.Errorf("%s %s: got Content-Encoding %q", test.method, test.path, encoding)
		}
	}
	if got := connections.Load(); got != 1 {
		t.Errorf("opened %d connections, want 1", got)
	}
}
