package httpclient

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
)

// TestDefaultHTTPClientConfig verifies the default config strips identifying headers.
// Why: Privacy-protecting header removal is critical for I2P anonymity.
func TestDefaultHTTPClientConfig(t *testing.T) {
	config := DefaultHTTPClientConfig()

	if config.OnRequest == nil {
		t.Fatal("DefaultHTTPClientConfig().OnRequest should not be nil")
	}
	if config.OnResponse == nil {
		t.Fatal("DefaultHTTPClientConfig().OnResponse should not be nil")
	}

	t.Run("strips identifying headers", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "http://example.i2p", nil)
		req.Header.Set("X-Forwarded-For", "192.168.1.1")
		req.Header.Set("X-Real-IP", "10.0.0.1")
		req.Header.Set("Via", "1.1 proxy.example.com")
		req.Header.Set("Client-IP", "172.16.0.1")
		req.Header.Set("True-Client-IP", "192.168.0.1")
		req.Header.Set("X-ProxyUser-Ip", "10.10.10.10")

		if err := config.OnRequest(req); err != nil {
			t.Fatalf("OnRequest returned error: %v", err)
		}

		headersToCheck := []string{
			"X-Forwarded-For", "X-Real-IP", "Via",
			"Client-IP", "True-Client-IP", "X-ProxyUser-Ip",
		}
		for _, header := range headersToCheck {
			if val := req.Header.Get(header); val != "" {
				t.Errorf("Header %s should be removed, got %q", header, val)
			}
		}
	})

	t.Run("normalizes empty User-Agent", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "http://example.i2p", nil)
		req.Header.Del("User-Agent")

		if err := config.OnRequest(req); err != nil {
			t.Fatalf("OnRequest returned error: %v", err)
		}

		ua := req.Header.Get("User-Agent")
		if ua == "" {
			t.Error("Empty User-Agent should be replaced with default")
		}
	})

	t.Run("replaces existing User-Agent", func(t *testing.T) {
		for url, want := range map[string]string{
			"http://example.i2p":  userAgentI2P,
			"http://example.com/": userAgentClearnet,
		} {
			req, _ := http.NewRequest("GET", url, nil)
			req.Header.Set("User-Agent", "CustomBrowser/1.0")

			if err := config.OnRequest(req); err != nil {
				t.Fatalf("OnRequest returned error: %v", err)
			}

			if got := req.Header.Get("User-Agent"); got != want {
				t.Errorf("%s: got User-Agent %q, want %q", url, got, want)
			}
		}
	})

	t.Run("strips what identifies the browser", func(t *testing.T) {
		tests := []struct {
			header, value string
			keep          bool
		}{
			{"Accept-Language", "de-AT,de;q=0.9", false},
			{"Accept-Charset", "utf-8", false},
			{"Accept-Encoding", "gzip", true},
			{"From", "user@example.com", false},
			{"Referer", "http://other.i2p/page", false},
			{"Authorization", "NTLM TlRMTVNTUAAB", false},
			{"Authorization", "Negotiate TlRMTVNTUAAB", false},
			{"Authorization", "Basic dXNlcjpwYXNz", true},
			{"Cookie", "session=1", true},
		}
		for _, tt := range tests {
			req, _ := http.NewRequest("GET", "http://example.i2p", nil)
			req.Header.Set(tt.header, tt.value)

			if err := config.OnRequest(req); err != nil {
				t.Fatalf("OnRequest returned error: %v", err)
			}

			if kept := req.Header.Get(tt.header) == tt.value; kept != tt.keep {
				t.Errorf("%s: %s kept: %v, want %v", tt.header, tt.value, kept, tt.keep)
			}
		}
	})

	t.Run("sends I2P sites only the path of the Referer", func(t *testing.T) {
		for _, tt := range []struct{ site, referer, want string }{
			{"http://example.i2p/image.png", "http://example.i2p/page?a=b", "/page?a=b"},
			{"http://example.i2p/image.png", "http://example.i2p", "/"},
			{"http://example.i2p/image.png", "/page", ""},
			{"http://example.com/image.png", "http://example.com/page", "http://example.com/page"},
		} {
			req, _ := http.NewRequest("GET", tt.site, nil)
			req.Header.Set("Referer", tt.referer)

			if err := config.OnRequest(req); err != nil {
				t.Fatalf("OnRequest returned error: %v", err)
			}

			if got := req.Referer(); got != tt.want {
				t.Errorf("%s: got Referer %q for %q, want %q", tt.site, got, tt.referer, tt.want)
			}
		}
	})

	t.Run("preserves non-identifying headers", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "http://example.i2p", nil)
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Content-Type", "application/json")

		if err := config.OnRequest(req); err != nil {
			t.Fatalf("OnRequest returned error: %v", err)
		}

		if req.Header.Get("Accept") != "text/html" {
			t.Error("Accept header should be preserved")
		}
		if req.Header.Get("Content-Type") != "application/json" {
			t.Error("Content-Type header should be preserved")
		}
	})

	t.Run("OnResponse is no-op", func(t *testing.T) {
		resp := &http.Response{Header: http.Header{}}
		resp.Header.Set("Server", "nginx")

		if err := config.OnResponse(resp); err != nil {
			t.Fatalf("OnResponse returned error: %v", err)
		}
		// Client-side response filter is a no-op
		if resp.Header.Get("Server") != "nginx" {
			t.Error("Client OnResponse should not modify response headers")
		}
	})
}

// TestHTTPClientConstructorHasDefaultConfig verifies the constructor sets the privacy config.
func TestHTTPClientConstructorHasDefaultConfig(t *testing.T) {
	// We can't easily call NewHTTPClient without SAM, but we can verify
	// DefaultHTTPClientConfig returns a valid config
	config := DefaultHTTPClientConfig()
	if config.OnRequest == nil {
		t.Fatal("Default config should have OnRequest set")
	}
}

// TestProxyAnswers verifies that a running tunnel answers, and filters every
// request of a connection.
// Why: With the filter around the listener no answer ever reached the browser.
// Design: The filter itself answers in place of a site, so no router is needed.
func TestProxyAnswers(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().(*net.TCPAddr)
	_ = l.Close()

	tunnel := &HTTPClient{TunnelBase: i2ptunnel.TunnelBase{
		TunnelConfig: i2pconv.TunnelConfig{Interface: "127.0.0.1", Port: address.Port},
	}}
	tunnel.Config.OnRequest = func(req *http.Request) error {
		if err := defaultHTTPClientRequestFilter(req); err != nil {
			return err
		}
		return fmt.Errorf("%s via=%q", req.URL, req.Header.Get("Via"))
	}
	go func() { _ = tunnel.Start() }()
	for tunnel.Status() != i2ptunnel.I2PTunnelStatusRunning {
		time.Sleep(10 * time.Millisecond)
	}

	browser := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: address.String()})},
		Timeout:   10 * time.Second,
	}
	for range 2 {
		req, _ := http.NewRequest("GET", "http://example.i2p/page", nil)
		req.Header.Set("Via", "1.1 home")
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if want := `http://example.i2p/page via=""`; string(body) != want {
			t.Errorf("got %q, want %q", body, want)
		}
	}
}

// TestFilterProxy verifies that pages and their headers pass through the proxy.
func TestFilterProxy(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "via=%q", r.Header.Get("Via"))
	}))
	defer site.Close()
	proxy := goproxy.NewProxyHttpServer()
	config := DefaultHTTPClientConfig()
	config.OnResponse = func(resp *http.Response) error {
		resp.Header.Set("X-Seen", "yes")
		return nil
	}
	FilterProxy(proxy, config)
	server := httptest.NewServer(proxy)
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)

	browser := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return proxyURL, nil }}}
	req, _ := http.NewRequest("GET", site.URL, nil)
	req.Header.Set("Via", "1.1 home")
	resp, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `via=""` || resp.Header.Get("X-Seen") != "yes" {
		t.Errorf("got %q with X-Seen %q", body, resp.Header.Get("X-Seen"))
	}
}
