package httpclient

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
)

// TestWithConnectDelay verifies that the proxy asks for a connect delay, and
// that one from the configuration is kept.
func TestWithConnectDelay(t *testing.T) {
	config := i2pconv.TunnelConfig{Tunnel: map[string]interface{}{"startOnLoad": true}}
	got := withConnectDelay(config).Tunnel
	if got[connectDelayOption] != 500 || got["startOnLoad"] != true {
		t.Errorf("options = %v", got)
	}
	if len(config.Tunnel) != 1 {
		t.Errorf("changed the configuration to %v", config.Tunnel)
	}

	config.Tunnel[connectDelayOption] = 0
	if got := withConnectDelay(config).Tunnel[connectDelayOption]; got != 0 {
		t.Errorf("connect delay = %v, want 0 from the configuration", got)
	}
}

// TestSiteDoesNotAnswer verifies that the error names the site if a connection
// ends without a response.
func TestSiteDoesNotAnswer(t *testing.T) {
	site, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	go func() {
		for {
			conn, err := site.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Read(make([]byte, 4096))
			conn.Close()
		}
	}()

	proxy := goproxy.NewProxyHttpServer()
	DecompressResponses(proxy)
	server := httptest.NewServer(proxy)
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	resp, err := client.Get("http://" + site.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "127.0.0.1 did not answer") {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}
