package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-i2p/go-i2p/lib/config"
)

// newI2PControl starts an I2PControl server that knows only its latest token.
func newI2PControl(t *testing.T) (router *routerClient, expireToken func()) {
	t.Helper()
	token := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		switch {
		case req.Method == "Authenticate" && req.Params["Password"] == "secret":
			token++
			fmt.Fprintf(w, `{"result":{"API":1,"Token":"%d"}}`, token)
		case req.Method == "RouterInfo" && req.Params["Token"] == fmt.Sprint(token):
			fmt.Fprint(w, `{"result":{"i2p.router.version":"0.1.0-go","i2p.router.uptime":125958,
				"i2p.router.net.bw.inbound.15s":4984,"i2p.router.net.bw.outbound.15s":2500000,
				"i2p.router.net.tunnels.inbound":8,"i2p.router.net.tunnels.outbound":6,
				"i2p.router.netdb.activepeers":408,"i2p.router.netdb.knownpeers":660}}`)
		default:
			fmt.Fprint(w, `{"error":{"code":-32002,"message":"not allowed"}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return newRouterClient(config.I2PControlConfig{
		Address:  strings.TrimPrefix(srv.URL, "http://"),
		Password: "secret",
	}), func() { token++ }
}

func getHome(cg *ControllerGroup) string {
	w := httptest.NewRecorder()
	cg.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/home", nil))
	return w.Body.String()
}

// TestHomeShowsRouterStatus verifies the values on the home page, also after
// the token has expired.
func TestHomeShowsRouterStatus(t *testing.T) {
	router, expireToken := newI2PControl(t)
	cg := &ControllerGroup{router: router}

	for range 2 {
		page := getHome(cg)
		for _, want := range []string{
			"Connected", "5.0 kB/s", "2.5 MB/s", "408", "660 known", "8 / 6", "2m5s", "0.1.0-go",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%q is missing on the home page", want)
			}
		}
		expireToken()
	}
}

// TestHomeWithoutRouter verifies that the tunnels are shown while the router
// doesn't answer.
func TestHomeWithoutRouter(t *testing.T) {
	cg := &ControllerGroup{
		I2PTunnels: []Controller{{Config: &Config{I2PTunnel: &mockTunnel{name: "my-tunnel"}}}},
		router:     newRouterClient(config.I2PControlConfig{Address: "127.0.0.1:1"}),
	}
	page := getHome(cg)
	for _, want := range []string{"doesn&#39;t answer", "my-tunnel"} {
		if !strings.Contains(strings.ReplaceAll(page, "'", "&#39;"), want) {
			t.Errorf("%q is missing on the home page", want)
		}
	}
}

// TestRouterState verifies the state while the router starts.
func TestRouterState(t *testing.T) {
	for want, s := range map[string]RouterStatus{
		"Getting the first peers": {Reseeding: true},
		"Connecting":              {KnownPeers: 100},
		"Building tunnels":        {ActivePeers: 5, Inbound: 1},
		"Connected":               {ActivePeers: 5, Inbound: 1, Outbound: 1},
	} {
		if got := s.State(); got != want {
			t.Errorf("State() = %q, want %q", got, want)
		}
	}
}
