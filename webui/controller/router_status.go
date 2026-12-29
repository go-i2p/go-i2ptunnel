package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-i2p/go-i2p/lib/config"
)

// routerStatusTimeout limits how long the home page waits for the router.
const routerStatusTimeout = 2 * time.Second

// routerInfoKeys are the values that the home page shows.
var routerInfoKeys = []string{
	"i2p.router.version",
	"i2p.router.uptime",
	"i2p.router.net.status",
	"i2p.router.net.bw.inbound.15s",
	"i2p.router.net.bw.outbound.15s",
	"i2p.router.net.tunnels.inbound",
	"i2p.router.net.tunnels.outbound",
	"i2p.router.net.tunnels.participating",
	"i2p.router.netdb.knownpeers",
	"i2p.router.netdb.activepeers",
	"i2p.router.netdb.isreseeding",
}

// RouterStatus is the state of the router as shown on the home page.
type RouterStatus struct {
	Version       string  `json:"i2p.router.version"`
	UptimeMs      int64   `json:"i2p.router.uptime"`
	Network       int     `json:"i2p.router.net.status"`
	InboundBps    float64 `json:"i2p.router.net.bw.inbound.15s"`
	OutboundBps   float64 `json:"i2p.router.net.bw.outbound.15s"`
	Inbound       int     `json:"i2p.router.net.tunnels.inbound"`
	Outbound      int     `json:"i2p.router.net.tunnels.outbound"`
	Participating int     `json:"i2p.router.net.tunnels.participating"`
	KnownPeers    int     `json:"i2p.router.netdb.knownpeers"`
	ActivePeers   int     `json:"i2p.router.netdb.activepeers"`
	Reseeding     bool    `json:"i2p.router.netdb.isreseeding"`
}

// State describes in a few words how the router is doing.
func (s RouterStatus) State() string {
	switch {
	case s.Reseeding:
		return "Getting the first peers"
	case s.ActivePeers == 0:
		return "Connecting"
	case s.Inbound == 0 || s.Outbound == 0:
		return "Building tunnels"
	default:
		return "Connected"
	}
}

// Ready reports whether the router can reach I2P sites.
func (s RouterStatus) Ready() bool { return s.State() == "Connected" }

// Reachability describes the I2PControl network status.
func (s RouterStatus) Reachability() string {
	switch s.Network {
	case 0:
		return "OK"
	case 1:
		return "Testing"
	case 2, 4, 5, 6:
		return "Firewalled"
	case 3:
		return "Hidden"
	default:
		return fmt.Sprintf("Error %d", s.Network)
	}
}

// Uptime returns the uptime without fractions of a second.
func (s RouterStatus) Uptime() string {
	return (time.Duration(s.UptimeMs) * time.Millisecond).Truncate(time.Second).String()
}

// InboundRate returns the received data per second.
func (s RouterStatus) InboundRate() string { return formatRate(s.InboundBps) }

// OutboundRate returns the sent data per second.
func (s RouterStatus) OutboundRate() string { return formatRate(s.OutboundBps) }

func formatRate(bytesPerSecond float64) string {
	if bytesPerSecond >= 1e6 {
		return fmt.Sprintf("%.1f MB/s", bytesPerSecond/1e6)
	}
	return fmt.Sprintf("%.1f kB/s", bytesPerSecond/1e3)
}

// routerClient reads the state of the embedded router through its I2PControl
// server.
type routerClient struct {
	url      string
	password string
	http     http.Client

	mu    sync.Mutex
	token string
}

func newRouterClient(cfg config.I2PControlConfig) *routerClient {
	return &routerClient{
		url:      "http://" + cfg.Address + "/jsonrpc",
		password: cfg.Password,
		http:     http.Client{Timeout: routerStatusTimeout},
	}
}

// Status returns the current state of the router.
func (c *routerClient) Status() (*RouterStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.token != "" {
		if status, err := c.routerInfo(); err == nil {
			return status, nil
		}
	}
	// There is no token yet, or it has expired
	var auth struct{ Token string }
	if err := c.call("Authenticate", map[string]any{"API": 1, "Password": c.password}, &auth); err != nil {
		return nil, err
	}
	c.token = auth.Token
	return c.routerInfo()
}

func (c *routerClient) routerInfo() (*RouterStatus, error) {
	params := map[string]any{"Token": c.token}
	for _, key := range routerInfoKeys {
		params[key] = nil
	}
	status := new(RouterStatus)
	if err := c.call("RouterInfo", params, status); err != nil {
		return nil, err
	}
	return status, nil
}

func (c *routerClient) call(method string, params map[string]any, result any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	resp, err := c.http.Post(c.url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	var answer struct {
		Result json.RawMessage
		Error  *struct{ Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return errors.New(answer.Error.Message)
	}
	return json.Unmarshal(answer.Result, result)
}
