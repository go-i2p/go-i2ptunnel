package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
)

// TestNoticeCut verifies that a response that breaks off reaches the browser
// with an error after the part that arrived, and that one that is complete
// doesn't, even if only the end of the connection tells so.
func TestNoticeCut(t *testing.T) {
	var numbers strings.Builder
	for i := range 20000 {
		numbers.WriteString(strconv.Itoa(i) + " ")
	}
	page := numbers.String()
	data := string(compress(t, page))
	badChecksum := []byte(data)
	badChecksum[len(data)-8]++
	chunked := func(s string) string { return fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(s), s) }
	length := func(s string) string { return "Content-Length: " + strconv.Itoa(len(s)) + "\r\n" }
	const isChunked, isGzip = "Transfer-Encoding: chunked\r\n", "Content-Encoding: gzip\r\n"

	for _, test := range []struct {
		name, header, body string
		sent               int
		cut                bool
	}{
		{"length", length(page), page, len(page), false},
		{"length", length(page), page, len(page) / 2, true},
		{"chunked", isChunked, chunked(page), len(chunked(page)), false},
		{"chunked", isChunked, chunked(page), len(page) / 2, true},
		{"chunked", isChunked, chunked(page), len(chunked(page)) - 5, true},
		{"chunked", isChunked, chunked(page), 0, true},
		{"until closed", "", page, len(page), false},
		{"gzip, length", isGzip + length(data), data, len(data), false},
		{"gzip, length", isGzip + length(data), data, len(data) / 2, true},
		{"gzip, chunked", isGzip + isChunked, chunked(data), len(chunked(data)), false},
		{"gzip, chunked", isGzip + isChunked, chunked(data), len(data) / 2, true},
		{"gzip, until closed", isGzip, data, len(data), false},
		{"gzip, until closed", isGzip, data, len(data) / 2, true},
		{"gzip, wrong checksum", isGzip, string(badChecksum), len(data), false},
	} {
		t.Run(fmt.Sprintf("%s, %d of %d", test.name, test.sent, len(test.body)), func(t *testing.T) {
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, buf, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n" + test.header + "\r\n" + test.body[:test.sent])
				_ = buf.Flush()
			}))
			defer site.Close()

			proxy := goproxy.NewProxyHttpServer()
			proxy.Tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return net.Dial("tcp", site.Listener.Addr().String())
			}
			DecompressResponses(proxy)
			server := httptest.NewServer(flushHandler(proxy))
			defer server.Close()
			proxyURL, _ := url.Parse(server.URL)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableCompression: true}
			defer transport.CloseIdleConnections()

			resp, err := (&http.Client{Transport: transport}).Get("http://site.i2p/")
			if err != nil {
				t.Fatalf("the header must arrive in any case: %v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if !strings.HasPrefix(page, string(body)) || (test.sent > 1000 && len(body) < 1000) {
				t.Errorf("got %d bytes that are not the start of the page", len(body))
			}
			if test.cut != errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("got %d of %d bytes and error %v", len(body), len(page), err)
			}
			if !test.cut && string(body) != page {
				t.Errorf("got %d of %d bytes", len(body), len(page))
			}
		})
	}
}
