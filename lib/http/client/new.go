package httpclient

import (
	"context"
	"log"
	"maps"
	"net"
	"net/http"
	"strings"
	"time"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
)

// nameCheckInterval is how often the router and the address book are asked again
// for a name that the jump service is looking up.
const nameCheckInterval = 2 * time.Second

// NewHTTPClient creates a new HTTP Client tunnel with the given configuration
func NewHTTPClient(config i2pconv.TunnelConfig, samAddr string) (*HTTPClient, error) {
	garlic, err := i2ptunnel.NewGarlicFromConfig(withConnectDelay(config), samAddr)
	if err != nil {
		return nil, err
	}
	// Create an HTTP client that routes through I2P so the jump service
	// (which lives at stats.i2p) can be reached. Without this, lookups
	// for human-readable .i2p hostnames would fail with DNS errors.
	jumpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: garlic.DialContext,
		},
		Timeout: 30 * time.Second,
	}
	h := &HTTPClient{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig:    config,
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStopped,
		},
		Garlic:   garlic,
		Config:   DefaultHTTPClientConfig(),
		done:     make(chan struct{}),
		Jump:     NewJumpService(jumpClient, DefaultJumpServiceURL),
		Book:     addressbook.New(addressbook.DefaultDir),
		Outproxy: &Outproxy{},
	}
	if err := h.applyConfigOptions(config); err != nil {
		_ = garlic.Close()
		return nil, err
	}
	return h, nil
}

// connectDelayOption is how many milliseconds a connection waits for its first
// data, to send it along with the connection request. A browser always sends
// first, so this saves a round trip. Java I2P uses 500 for its HTTP proxy too.
const connectDelayOption = "i2p.streaming.connectDelay"

// withConnectDelay returns config with a connect delay, unless it has one.
func withConnectDelay(config i2pconv.TunnelConfig) i2pconv.TunnelConfig {
	if _, ok := config.Tunnel[connectDelayOption]; ok {
		return config
	}
	options := map[string]interface{}{connectDelayOption: 500}
	maps.Copy(options, config.Tunnel)
	config.Tunnel = options
	return config
}

// DialContext connects to addr over the I2P network, routing clearnet
// addresses through the outproxy when configured.
func (h *HTTPClient) DialContext(ctx context.Context, network, addr string) (c net.Conn, err error) {
	host, _, _ := net.SplitHostPort(addr)
	if host == "" {
		host = addr
	}
	// Snapshot fields under fieldsMu to prevent races with SetOptions.
	h.fieldsMu.RLock()
	outproxy := h.Outproxy
	h.fieldsMu.RUnlock()
	// Clearnet addresses (non-.i2p) are routed through the outproxy.
	// I2P addresses are dialed directly.
	if !IsI2PAddress(host) || outproxy.DialedAt(addr) {
		return dialOutproxySnapshot(outproxy, h.Garlic, network, addr)
	}
	return DialI2P(ctx, h.Garlic, h.resolveBook, h.resolveJump, network, addr)
}

// Dial connects to addr over the I2P network without an explicit context.
func (h *HTTPClient) Dial(network, addr string) (c net.Conn, err error) {
	host, _, _ := net.SplitHostPort(addr)
	if host == "" {
		host = addr
	}
	// Snapshot fields under fieldsMu to prevent races with SetOptions.
	h.fieldsMu.RLock()
	outproxy := h.Outproxy
	h.fieldsMu.RUnlock()
	// Clearnet addresses route through outproxy; I2P addresses dial directly.
	if !IsI2PAddress(host) || outproxy.DialedAt(addr) {
		return dialOutproxySnapshot(outproxy, h.Garlic, network, addr)
	}
	return DialI2P(context.Background(), h.Garlic, h.resolveBook, h.resolveJump, network, addr)
}

// DialI2P connects to an .i2p address. A name that the router doesn't know is
// looked up in the address book, with book, and then with the jump service, with
// jump. Both return addr if they don't know the name either.
func DialI2P(ctx context.Context, garlic interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}, book, jump func(addr string) string, network, addr string,
) (net.Conn, error) {
	dial := func() (conn net.Conn, known bool, err error) {
		conn, err = garlic.DialContext(ctx, network, addr)
		if !isUnresolved(err) {
			return conn, true, err
		}
		if dest := book(addr); dest != addr {
			conn, err = garlic.DialContext(ctx, network, dest)
			return conn, true, err
		}
		return nil, false, err
	}
	if conn, known, err := dial(); known {
		return conn, err
	}
	resolved := make(chan string, 1)
	go func() { resolved <- jump(addr) }()
	again := time.NewTicker(nameCheckInterval)
	defer again.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case dest := <-resolved:
			return garlic.DialContext(ctx, network, dest)
		case <-again.C:
			// An address book may have got the name meanwhile.
			if conn, known, err := dial(); known {
				return conn, err
			}
		}
	}
}

// isUnresolved reports whether a dial failed because the router doesn't know
// the name.
func isUnresolved(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Unable to resolve")
}

// resolveBook looks up addr in the address book.
func (h *HTTPClient) resolveBook(addr string) string {
	h.fieldsMu.RLock()
	defer h.fieldsMu.RUnlock()
	return h.Book.Resolve(addr)
}

// resolveJump attempts to resolve a human-readable .i2p hostname using an
// address helper or the configured jump service. If the jump service is disabled
// or the hostname doesn't need resolution, the original address is returned.
func (h *HTTPClient) resolveJump(addr string) string {
	if resolved := h.Helpers.Resolve(addr); resolved != addr {
		return resolved
	}
	h.fieldsMu.RLock()
	jump := h.Jump
	h.fieldsMu.RUnlock()
	return resolveJumpSnapshot(jump, addr)
}

// resolveJumpSnapshot resolves a .i2p hostname using a pre-snapshotted JumpService
// reference, avoiding a data race with SetOptions().
func resolveJumpSnapshot(jump *JumpService, addr string) string {
	if jump == nil {
		return addr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
		port = ""
	}
	if !NeedsJump(host) {
		return addr
	}
	dest, err := jump.Lookup(host)
	if err != nil {
		log.Printf("jump service lookup failed for %s: %v", host, err)
		return addr
	}
	if port != "" {
		return net.JoinHostPort(dest, port)
	}
	return dest
}
