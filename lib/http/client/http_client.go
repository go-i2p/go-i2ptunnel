// Package httpclient implements an HTTP proxy that enables local applications
// to access I2P services via standard HTTP and CONNECT methods.
package httpclient

/**
HTTP Client
-----------

The HTTP Client implements a proxy server that enables HTTP/S traffic between local applications and I2P network services. It acts as an intermediary, handling all standard HTTP methods and CONNECT requests.

```
[Browser/App] <-> [I2P HTTP Client] <-> [I2P Network] <-> [I2P Services]
    :8118           (HTTP Proxy)         Encrypted        Web Servers
                    |
               - Protocol handling
               - Header management
               - Connection routing
```

Key features:
- Supports HTTP, HTTPS and CONNECT methods
- Proxies requests between local clients and I2P services
- Manages HTTP headers and connection states
- Handles protocol negotiation and routing
**/

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	httpinspector "github.com/go-i2p/go-connfilter/http"
	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	"github.com/go-i2p/go-i2ptunnel/lib/metrics"
	"github.com/go-i2p/onramp"

	"github.com/elazarl/goproxy"
)

var implementHTTPClient i2ptunnel.I2PTunnel = &HTTPClient{}

// HTTPClient is an HTTP proxy tunnel that listens on a local port and forwards
// browser-style HTTP/HTTPS traffic into the I2P network. It supports jump-service
// hostname resolution (for human-readable .i2p addresses), outproxy routing (for
// clearnet destinations), and request filtering via httpinspector.
type HTTPClient struct {
	// I2P Connection to listen to the I2P network
	*onramp.Garlic
	// TunnelBase provides Name, ID, Type, Status, Error, SetTunnelMetrics, SetStatus, RecordError, and the common Options/SetOptions keys.
	i2ptunnel.TunnelBase
	// The http filtering configuration
	httpinspector.Config
	// The proxy server
	*goproxy.ProxyHttpServer
	// The http server
	*http.Server
	// Channel for shutdown signaling
	done chan struct{}
	// Ensures the done channel is only closed once to prevent panic
	stopOnce sync.Once
	// Mutex for server operations
	mu sync.Mutex
	// Mutex protecting Jump, Book and Outproxy fields from concurrent read/write access.
	// Separate from mu (held for the entire Start→Serve lifetime) to avoid deadlocks
	// when dial handlers read these fields during active request serving.
	fieldsMu sync.RWMutex
	// Jump service client for resolving human-readable .i2p hostnames
	Jump *JumpService
	// Book has the names from address book subscriptions
	Book *addressbook.Book
	// Outproxy for routing clearnet HTTP requests through I2P
	Outproxy *Outproxy
	// Helpers holds the addresses from address helper links
	Helpers AddressHelpers
	// Context for cleanup
	ctx    context.Context
	cancel context.CancelFunc
}

// connectDial handles HTTPS CONNECT method requests.
// Routes I2P addresses directly and clearnet addresses through the outproxy.
// Used as goproxy's ConnectDial callback.
func (h *HTTPClient) connectDial(network, addr string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(addr)
	if host == "" {
		host = addr
	}
	// Snapshot fields under fieldsMu to prevent races with SetOptions.
	h.fieldsMu.RLock()
	outproxy := h.Outproxy
	h.fieldsMu.RUnlock()
	var (
		conn net.Conn
		err  error
	)
	if !IsI2PAddress(host) {
		conn, err = outproxy.Connect(h.Garlic, network, addr)
	} else {
		conn, err = DialI2P(context.Background(), h.Garlic, h.resolveBook, h.resolveJump, network, addr)
	}
	if err != nil {
		if h.Metrics != nil {
			h.Metrics.RecordConnectionFailed()
		}
		return nil, err
	}
	if h.Metrics != nil {
		h.Metrics.RecordConnection()
	}
	return metrics.WrapConn(conn, h.Metrics), nil
}

// Get the tunnel's I2P address
func (h *HTTPClient) Address() string {
	// For HTTP client proxy, return the service address if available
	if h.Garlic != nil && h.Garlic.ServiceKeys != nil {
		return h.Garlic.ServiceKeys.Addr().Base32()
	}
	return ""
}

// Get the tunnel's local host:port
func (h *HTTPClient) LocalAddress() (string, error) {
	addr := net.JoinHostPort(h.TunnelConfig.Interface, strconv.Itoa(h.TunnelConfig.Port))
	return addr, nil
}

// Start the tunnel
func (h *HTTPClient) Start() error {
	h.mu.Lock()
	if h.ProxyHttpServer != nil {
		h.mu.Unlock()
		return nil // Already started
	}

	// Create context for managing goroutines
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.done = make(chan struct{})
	h.stopOnce = sync.Once{}
	h.SetStatus(i2ptunnel.I2PTunnelStatusStarting)
	proxy := goproxy.NewProxyHttpServer()
	h.ProxyHttpServer = proxy
	h.ProxyHttpServer.Tr.DialContext = h.DialContext
	DecompressResponses(proxy)
	h.ProxyHttpServer.Tr.Proxy = func(req *http.Request) (*url.URL, error) {
		h.fieldsMu.RLock()
		defer h.fieldsMu.RUnlock()
		return h.Outproxy.ProxyFor(req.URL.Host)
	}
	// Route HTTPS CONNECT requests through outproxy for clearnet addresses.
	// Without this, only plain HTTP requests would be outproxied.
	h.ProxyHttpServer.ConnectDial = h.connectDial
	h.Helpers.FilterProxy(proxy)
	FilterProxy(proxy, h.Config)
	// set up local listener
	listener, err := net.Listen("tcp", net.JoinHostPort(h.Interface, strconv.Itoa(h.Port)))
	if err != nil {
		h.mu.Unlock()
		return err
	}
	h.Server = &http.Server{}
	h.Server.Handler = flushHandler(h.ProxyHttpServer)
	h.SetStatus(i2ptunnel.I2PTunnelStatusRunning)
	if h.Metrics != nil {
		h.Metrics.RecordStart()
	}
	server := h.Server
	h.fieldsMu.RLock()
	go h.Book.Run(h.ctx, h.DialContext)
	go h.openSession(h.Garlic)
	h.fieldsMu.RUnlock()
	// Stop needs the lock while the server runs.
	h.mu.Unlock()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		h.SetStatus(i2ptunnel.I2PTunnelStatusFailed)
		h.RecordError(err)
		return err
	}
	return nil
}

// openSession builds the tunnels ahead of the first request. If that fails, the
// next request tries it again.
func (h *HTTPClient) openSession(garlic *onramp.Garlic) {
	if garlic == nil {
		return
	}
	if _, err := garlic.Primary(); err != nil {
		log.Printf("failed to open the I2P session of %q: %v", h.Name(), err)
	}
}

// shutdownTimeout is the maximum time to wait for graceful HTTP server shutdown.
// After this duration, Shutdown returns context.DeadlineExceeded and in-flight
// connections are abandoned. 30 seconds is generous for most HTTP workloads.
const shutdownTimeout = 30 * time.Second

// Stop the tunnel. Safe to call multiple times.
// Uses a bounded timeout context to prevent indefinite blocking on lingering connections.
// Closes the Garlic (I2P SAM session) to release network resources.
func (h *HTTPClient) Stop() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.Server != nil {
		h.SetStatus(i2ptunnel.I2PTunnelStatusStopping)
		h.stopOnce.Do(func() {
			close(h.done)
		})
		// Always use a timeout-bounded context for shutdown.
		// Previously this used h.ctx (which could be nil if Start() never ran)
		// or fell back to context.Background() (which has no deadline).
		// Either path could block indefinitely with lingering connections.
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer shutdownCancel()
		if err := h.Server.Shutdown(shutdownCtx); err != nil {
			h.RecordError(err)
			return err
		}
		if h.Garlic != nil {
			h.Garlic.Close()
		}
		if h.cancel != nil {
			h.cancel()
		}
		h.Server = nil
		h.ProxyHttpServer = nil
		h.SetStatus(i2ptunnel.I2PTunnelStatusStopped)
		if h.Metrics != nil {
			h.Metrics.RecordStop()
		}
	}
	return nil
}

// Get the tunnel's I2P target. Nil in the case of one-to-many clients like SOCKS5 and HTTP
func (h *HTTPClient) Target() string {
	return ""
}

// Get the tunnel's options
func (h *HTTPClient) Options() map[string]string {
	options := i2ptunnel.BuildCommonOptions(h.TunnelConfig)
	h.fieldsMu.RLock()
	if h.Jump != nil {
		options["jumpservice"] = h.Jump.URL()
	}
	options["addressbook"] = h.Book.Dir()
	if h.Outproxy != nil && h.Outproxy.Address != "" {
		options["outproxy"] = h.Outproxy.Address
		if h.Outproxy.Enabled {
			options["outproxy.enabled"] = "true"
		} else {
			options["outproxy.enabled"] = "false"
		}
	}
	h.fieldsMu.RUnlock()
	return options
}

// Set the tunnel's options
func (h *HTTPClient) SetOptions(opts map[string]string) error {
	if err := i2ptunnel.ApplyCommonOptions(opts, &h.TunnelConfig); err != nil {
		return err
	}
	if err := validateHTTPClientOpts(opts); err != nil {
		return err
	}
	h.fieldsMu.Lock()
	defer h.fieldsMu.Unlock()
	h.applyHTTPClientOpts(opts)
	return nil
}

// validateHTTPClientOpts validates option values before they are applied.
func validateHTTPClientOpts(opts map[string]string) error {
	if outAddr, ok := opts["outproxy"]; ok && outAddr != "" {
		if !IsI2PAddress(outAddr) {
			return fmt.Errorf("outproxy address must be an I2P address (.i2p), got %q", outAddr)
		}
	}
	return nil
}

// ConfigOptions returns the proxy settings under options in the configuration
// file, in the form SetOptions takes them. An outproxy is enabled if there is
// no outproxy.enabled.
func ConfigOptions(config i2pconv.TunnelConfig) map[string]string {
	opts := make(map[string]string)
	for _, key := range []string{"jumpservice", "addressbook", "outproxy", "outproxy.enabled"} {
		if value, ok := config.Tunnel[key]; ok {
			opts[key] = fmt.Sprint(value)
		}
	}
	if _, ok := opts["outproxy.enabled"]; !ok && opts["outproxy"] != "" {
		opts["outproxy.enabled"] = "true"
	}
	return opts
}

// applyConfigOptions applies the proxy settings of config.
func (h *HTTPClient) applyConfigOptions(config i2pconv.TunnelConfig) error {
	opts := ConfigOptions(config)
	if err := validateHTTPClientOpts(opts); err != nil {
		return err
	}
	h.fieldsMu.Lock()
	defer h.fieldsMu.Unlock()
	h.applyHTTPClientOpts(opts)
	return nil
}

// applyHTTPClientOpts applies pre-validated options under the caller's fieldsMu.
func (h *HTTPClient) applyHTTPClientOpts(opts map[string]string) {
	if jumpURL, ok := opts["jumpservice"]; ok {
		h.applyJumpOption(jumpURL)
	}
	if dir, ok := opts["addressbook"]; ok {
		h.Book = addressbook.New(dir)
	}
	if outAddr, ok := opts["outproxy"]; ok {
		h.applyOutproxyAddress(outAddr)
	}
	if enabledStr, ok := opts["outproxy.enabled"]; ok {
		h.applyOutproxyEnabled(enabledStr)
	}
}

func (h *HTTPClient) applyJumpOption(jumpURL string) {
	if jumpURL == "" {
		h.Jump = nil
		return
	}
	if h.Jump != nil {
		h.Jump = NewJumpService(h.Jump.client, jumpURL)
	} else {
		h.Jump = NewJumpService(nil, jumpURL)
	}
}

func (h *HTTPClient) applyOutproxyAddress(outAddr string) {
	if h.Outproxy == nil {
		h.Outproxy = &Outproxy{}
	}
	if outAddr == "" {
		h.Outproxy.Address = ""
		h.Outproxy.Enabled = false
		return
	}
	h.Outproxy.Address = outAddr
	h.Outproxy.Enabled = true
}

func (h *HTTPClient) applyOutproxyEnabled(enabledStr string) {
	if h.Outproxy == nil {
		h.Outproxy = &Outproxy{}
	}
	h.Outproxy.Enabled = enabledStr == "true" || enabledStr == "1" || enabledStr == "yes"
}

// LoadConfig loads tunnel configuration from a file and updates the tunnel settings.
// The tunnel must be stopped before calling LoadConfig to prevent inconsistent state.
func (h *HTTPClient) LoadConfig(path string) error {
	if err := i2ptunnel.CheckTunnelStopped(h.Status()); err != nil {
		return err
	}
	newConfig, err := i2ptunnel.ParseConfigFile(path)
	if err != nil {
		return err
	}
	if newConfig.Type != "httpclient" {
		return fmt.Errorf("config file contains %s tunnel, expected httpclient", newConfig.Type)
	}
	if err := h.applyConfigOptions(*newConfig); err != nil {
		return err
	}
	h.TunnelConfig = *newConfig
	return nil
}
