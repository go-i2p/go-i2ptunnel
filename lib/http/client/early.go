package httpclient

import (
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
)

// startWait is how long a request waits for the router. Most starts take less.
const startWait = 5 * time.Second

var startingPage = template.Must(template.New("starting").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>The router is starting</title>
<style>body{font-family:sans-serif;max-width:40em;margin:4em auto;padding:0 1em}</style>
</head>
<body>
<h1>The router is starting</h1>
<p><b>{{.Host}}</b> {{.Text}}</p>
<p>The router has been starting for {{.Time}}.</p>
</body>
</html>
`))

// EarlyPort is the port of a proxy that doesn't run yet. The embedded router
// takes seconds to start, sometimes minutes, and a browser shows a refused
// connection as an error page that stays. Here requests wait for the proxy. If
// that takes long, they get a page that says so and loads the site later.
type EarlyPort struct {
	server  *http.Server
	served  chan error // the result of server.Serve
	opened  time.Time
	wait    time.Duration
	started chan struct{} // closed once proxy is set
	proxy   http.Handler
}

// OpenEarlyPort opens a port and answers there until a proxy takes over.
func OpenEarlyPort(host string, port int) (*EarlyPort, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	p := &EarlyPort{
		served:  make(chan error, 1),
		opened:  time.Now(),
		wait:    startWait,
		started: make(chan struct{}),
	}
	p.server = &http.Server{Handler: p}
	go func() { p.served <- p.server.Serve(listener) }()
	return p, nil
}

// Close closes the port and all connections.
func (p *EarlyPort) Close() error { return p.server.Close() }

// start passes the waiting and all later requests to proxy.
func (p *EarlyPort) start(proxy http.Handler) {
	p.proxy = proxy
	close(p.started)
}

func (p *EarlyPort) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case <-p.started:
	default:
		timeout := time.NewTimer(p.wait)
		defer timeout.Stop()
		tooLong := timeout.C
		if r.Method == http.MethodConnect {
			// A browser doesn't show a page that answers this.
			tooLong = nil
		}
		select {
		case <-p.started:
		case <-r.Context().Done():
			return
		case <-tooLong:
			p.stillStarting(w, r)
			return
		}
	}
	p.proxy.ServeHTTP(w, r)
}

// stillStarting answers a request that waited too long. When the page loads
// again, the browser keeps showing it until there is an answer.
func (p *EarlyPort) stillStarting(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Retry-After", "1")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Error(w, "The I2P router is still starting.", http.StatusServiceUnavailable)
		return
	}
	page := struct {
		Host, Text string
		Time       time.Duration
	}{
		Host: r.Host,
		Text: "can be loaded once it has started. Please try again in a moment.",
		Time: time.Since(p.opened).Round(time.Second),
	}
	if r.Method == http.MethodGet {
		page.Text = "opens by itself when the router is ready. The first start can take a few minutes. If it takes longer, check the internet connection."
		// Scripts may be blocked, so the browser does it without one.
		header.Set("Refresh", "1")
	}
	header.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = startingPage.Execute(w, page)
}

// UseEarlyPort makes the next Start take over p instead of opening the port.
func (h *HTTPClient) UseEarlyPort(p *EarlyPort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.early = p
}

// failStart records why the proxy has no port. The caller holds h.mu.
func (h *HTTPClient) failStart(err error) {
	h.cancel()
	h.ProxyHttpServer = nil
	h.SetStatus(i2ptunnel.I2PTunnelStatusFailed)
	h.RecordError(err)
}
