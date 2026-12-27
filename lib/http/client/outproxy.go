package httpclient

/**
HTTP Outproxy
-------------

Routes clearnet (non-I2P) HTTP requests through an I2P outproxy service.
An outproxy is an I2P destination that accepts HTTP proxy requests and
forwards them to the clearnet internet, acting as an exit node.

```
[Browser] -> http://example.com/page
                    |
             [I2P HTTP Client Proxy]
                    |
         Is it *.i2p? ─── Yes ──> Dial via I2P (direct)
                    |
                   No (clearnet)
                    |
         Outproxy configured? ─── No ──> Reject with error page
                    |
                  Yes
                    |
         Dial outproxy's I2P address
                    |
         Forward HTTP request through I2P tunnel to outproxy
                    |
         Outproxy fetches clearnet content and returns it
```

This mirrors the Java I2P HTTP client tunnel's outproxy behavior.
The outproxy address is configurable via Options()/SetOptions().
When disabled, clearnet requests receive a friendly error.

Security note: Using an outproxy means the outproxy operator can see
your clearnet traffic. Only use trusted outproxies for sensitive traffic.
**/

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Outproxy holds the configuration for routing clearnet requests through
// an I2P outproxy service. When enabled, non-I2P HTTP requests are tunneled
// through the specified I2P destination instead of being rejected.
//
// Thread safety: Outproxy is only modified via SetOptions() which is
// documented as not safe for concurrent use with Start().
type Outproxy struct {
	// Address is the I2P destination of the outproxy service.
	// Can be a human-readable name (e.g., "outproxy.i2p") or
	// a base32 address (e.g., "abc...xyz.b32.i2p").
	// Empty string disables outproxy routing.
	Address string

	// Enabled controls whether clearnet requests are forwarded.
	// When false, clearnet requests are rejected with an error.
	// Both Enabled and Address must be set for outproxy to work.
	Enabled bool
}

// IsActive reports whether the outproxy is configured and enabled.
func (o *Outproxy) IsActive() bool {
	return o != nil && o.Enabled && o.Address != ""
}

// IsI2PAddress reports whether the given host is an I2P network address.
// Returns true for any address ending in ".i2p" (including ".b32.i2p").
// Returns false for clearnet addresses, empty strings, and addresses
// that only happen to contain "i2p" elsewhere in the string.
func IsI2PAddress(host string) bool {
	host = stripPort(host)
	if host == "" {
		return false
	}
	return strings.HasSuffix(strings.ToLower(host), ".i2p")
}

// dialOutproxy connects to the configured outproxy's I2P address.
// The calling HTTP proxy (goproxy) will send the actual HTTP request
// through this connection, and the outproxy will forward it to the
// clearnet destination.
//
// Returns a descriptive error if the outproxy is not configured,
// allowing callers to present a user-friendly rejection message.
func (h *HTTPClient) dialOutproxy(ctx context.Context, network, addr string) (net.Conn, error) {
	if !h.Outproxy.IsActive() {
		return nil, fmt.Errorf(
			"clearnet address %s cannot be reached: no outproxy configured",
			stripPort(addr),
		)
	}

	// Build the outproxy dial address.
	// The outproxy is an I2P HTTP proxy, so we connect on port 80 by default.
	outproxyAddr := h.Outproxy.Address
	if !strings.Contains(outproxyAddr, ":") {
		outproxyAddr = net.JoinHostPort(outproxyAddr, "80")
	}

	conn, err := h.Garlic.DialContext(ctx, network, outproxyAddr)
	if err != nil {
		return nil, fmt.Errorf("outproxy dial failed (%s): %w", h.Outproxy.Address, err)
	}
	return conn, nil
}

// dialOutproxyNoCtx is the non-context version of dialOutproxy,
// used for goproxy's ConnectDial callback (HTTPS CONNECT method).
func (h *HTTPClient) dialOutproxyNoCtx(network, addr string) (net.Conn, error) {
	return h.dialOutproxy(context.Background(), network, addr)
}

// outproxyDialTimeout is the maximum time allowed to establish a connection
// to the outproxy via I2P. Without a timeout, unresponsive outproxies cause
// goroutine accumulation in the proxy's CONNECT handler.
const outproxyDialTimeout = 30 * time.Second

// dialOutproxySnapshot connects to an outproxy using a pre-snapshotted Outproxy reference,
// avoiding a data race with SetOptions() which may replace h.Outproxy concurrently.
// Uses a bounded timeout to prevent indefinite blocking on unresponsive outproxies.
func dialOutproxySnapshot(outproxy *Outproxy, garlic interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}, network, addr string,
) (net.Conn, error) {
	if !outproxy.IsActive() {
		return nil, fmt.Errorf(
			"clearnet address %s cannot be reached: no outproxy configured",
			stripPort(addr),
		)
	}
	ctx, cancel := context.WithTimeout(context.Background(), outproxyDialTimeout)
	defer cancel()
	conn, err := garlic.DialContext(ctx, network, outproxy.dialAddress())
	if err != nil {
		return nil, fmt.Errorf("outproxy dial failed (%s): %w", outproxy.Address, err)
	}
	return conn, nil
}

// connectTimeout is how long the outproxy may take to open a connection.
const connectTimeout = 60 * time.Second

// ProxyFor returns the outproxy as proxy for requests to host, or nil for I2P
// hosts. It is an error if host may not or can not be reached.
func (o *Outproxy) ProxyFor(host string) (*url.URL, error) {
	if IsI2PAddress(host) {
		return nil, nil
	}
	if isLocalHost(host) {
		return nil, fmt.Errorf("local address %s is not opened through the proxy", stripPort(host))
	}
	if !o.IsActive() {
		return nil, fmt.Errorf("clearnet address %s cannot be reached: no outproxy configured", stripPort(host))
	}
	return &url.URL{Scheme: "http", Host: o.dialAddress()}, nil
}

// dialAddress returns the address of the outproxy with a port, 80 by default.
func (o *Outproxy) dialAddress() string {
	if strings.Contains(o.Address, ":") {
		return o.Address
	}
	return net.JoinHostPort(o.Address, "80")
}

// DialedAt reports whether addr is the address the outproxy is dialed at.
func (o *Outproxy) DialedAt(addr string) bool {
	return o.IsActive() && addr == o.dialAddress()
}

// Connect opens a connection to addr through the outproxy, for a CONNECT request.
func (o *Outproxy) Connect(garlic interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}, network, addr string,
) (net.Conn, error) {
	if _, err := o.ProxyFor(addr); err != nil {
		return nil, err
	}
	conn, err := dialOutproxySnapshot(o, garlic, network, addr)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(connectTimeout))
	reader := bufio.NewReader(conn)
	_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
	var resp *http.Response
	if err == nil {
		resp, err = http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	}
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("answered %s", resp.Status)
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("outproxy %s did not connect to %s: %w", o.Address, addr, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return &bufferedConn{Conn: conn, reader: reader}, nil
}

// bufferedConn reads what reader already has before the rest of the connection.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

// isLocalHost reports whether host is on this computer or in a private network,
// or has no dot, like the names of computers in a home network.
func isLocalHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsGlobalUnicast() || ip.IsPrivate()
	}
	return !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local")
}
