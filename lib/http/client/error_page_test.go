package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
)

func TestShowErrorPages(t *testing.T) {
	const browser = "text/html,application/xhtml+xml,*/*;q=0.8"
	tests := []struct {
		name, method, url, accept string
		err                       error
		status                    int
		want                      string
		again                     bool
	}{
		{"no answer", http.MethodGet, "http://site.i2p/page?a=1&b=2", browser, errors.New("connection reset"), http.StatusBadGateway, "The site did not answer", true},
		{"timeout", http.MethodGet, "http://site.i2p/", browser, context.DeadlineExceeded, http.StatusGatewayTimeout, "The site did not answer", true},
		{"unknown name", http.MethodGet, "http://site.i2p/", browser, errors.New("Unable to resolve site.i2p"), http.StatusBadGateway, "Site not found", true},
		{"offline", http.MethodGet, "http://site.i2p/", browser, errors.New("Unable to resolve abcd.b32.i2p"), http.StatusBadGateway, "The site did not answer", true},
		{"no outproxy", http.MethodGet, "http://example.com/", browser, errors.New("no outproxy configured"), http.StatusBadGateway, "Not an I2P site", true},
		{"form", http.MethodPost, "http://site.i2p/", browser, errors.New("connection reset"), http.StatusBadGateway, "The site did not answer", false},
		{"escaped", http.MethodGet, "http://site.i2p/", browser, errors.New("<script>"), http.StatusBadGateway, "&lt;script&gt;", true},
		{"image", http.MethodGet, "http://site.i2p/logo.png", "image/webp,*/*;q=0.8", errors.New("connection reset"), http.StatusInternalServerError, "connection reset", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxy := goproxy.NewProxyHttpServer()
			proxy.Tr = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, tt.err
			}}
			ShowErrorPages(proxy)
			server := httptest.NewServer(proxy)
			defer server.Close()

			proxyURL, _ := url.Parse(server.URL)
			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
			req, err := http.NewRequest(tt.method, tt.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", tt.accept)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tt.status || !strings.Contains(string(body), tt.want) {
				t.Errorf("got %d %s, want %d with %q", resp.StatusCode, body, tt.status, tt.want)
			}
			if again := strings.Contains(string(body), "Try again"); again != tt.again {
				t.Errorf("offers to try again: %v, want %v", again, tt.again)
			}
		})
	}
}
