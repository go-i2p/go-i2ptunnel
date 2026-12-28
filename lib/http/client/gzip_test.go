package httpclient

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

func compress(t *testing.T, page string) []byte {
	t.Helper()
	var data bytes.Buffer
	w := gzip.NewWriter(&data)
	if _, err := io.WriteString(w, page); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func newGzipTestClient(t *testing.T) *http.Client {
	t.Helper()
	proxy := goproxy.NewProxyHttpServer()
	DecompressResponses(proxy)
	server := httptest.NewServer(flushHandler(proxy))
	t.Cleanup(server.Close)
	proxyURL, _ := url.Parse(server.URL)
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableCompression: true},
		Timeout:   5 * time.Second,
	}
}

// TestDecompressResponses_OpenConnection verifies that a compressed page is
// complete when the site keeps the connection open after it.
func TestDecompressResponses_OpenConnection(t *testing.T) {
	page := strings.Repeat("I2P page ", 10000)
	done := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nConnection: close\r\n\r\n")
		_, _ = buf.Write(compress(t, page))
		_ = buf.Flush()
		<-done
	}))
	defer site.Close()
	defer close(done)

	resp, err := newGzipTestClient(t).Get(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("got %d of %d bytes: %v", len(body), len(page), err)
	}
	if string(body) != page {
		t.Errorf("got %d bytes, want the %d bytes of the page", len(body), len(page))
	}
}

// TestDecompressResponses_Reuse verifies that connections are used again, and
// that parts of a page and pages that aren't compressed arrive unchanged.
func TestDecompressResponses_Reuse(t *testing.T) {
	page := strings.Repeat("I2P page ", 1000)
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/plain" || r.Header.Get("Accept-Encoding") != "gzip" {
			http.ServeContent(w, r, "page.txt", time.Time{}, strings.NewReader(page))
			return
		}
		data := compress(t, page)
		w.Header().Set("Content-Encoding", "gzip")
		if r.URL.Path == "/length" {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		_, _ = w.Write(data[:10])
		if r.URL.Path == "/chunked" {
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write(data[10:])
	}))
	connections := 0
	site.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections++
		}
	}
	site.Start()
	defer site.Close()

	client := newGzipTestClient(t)
	for _, test := range []struct{ path, byteRange, want string }{
		{"/length", "", page},
		{"/chunked", "", page},
		{"/plain", "", page},
		{"/length", "bytes=4-7", page[4:8]},
	} {
		req, _ := http.NewRequest(http.MethodGet, site.URL+test.path, nil)
		if test.byteRange != "" {
			req.Header.Set("Range", test.byteRange)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != test.want {
			t.Errorf("%s %s: got %d bytes and error %v, want %d bytes", test.path, test.byteRange, len(body), err, len(test.want))
		}
		if encoding := resp.Header.Get("Content-Encoding"); encoding != "" {
			t.Errorf("%s: got Content-Encoding %q", test.path, encoding)
		}
	}
	if connections != 1 {
		t.Errorf("opened %d connections, want 1", connections)
	}
}
