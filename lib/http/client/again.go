package httpclient

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

// A site that restarted doesn't answer on old connections and doesn't refuse
// them either, and go-streaming only gives up after minutes. So if a used
// connection stays silent for twice as long as the site ever needed, within these
// limits, the request is sent again on a new one.
const (
	minSilence = 5 * time.Second
	maxSilence = 30 * time.Second

	// Java I2P sites also ignore visitors that open too many connections, 30 a
	// minute by default. So only one request per site is sent again at a time, and
	// the next one after this pause if that didn't help.
	againPause = time.Minute
)

// roundTripAgain sends a request that changes nothing a second time if the site
// seems to have lost the connection. The first answer counts.
func roundTripAgain(tr *http.Transport, req *http.Request) (*http.Response, error) {
	first := &try{}
	if req.Method != http.MethodGet && req.Method != http.MethodHead ||
		req.Body != nil && req.Body != http.NoBody || req.Header.Get("Upgrade") != "" {
		first.once = true
		return tr.RoundTrip(first.trace(req))
	}
	type answer struct {
		resp *http.Response
		err  error
	}
	var (
		taken        atomic.Bool // one of the answers counts
		answers      = make(chan answer, 1)
		cancelSecond context.CancelFunc
	)
	firstCtx, cancelFirst := context.WithCancel(req.Context())
	first.repeat = func(ended func(answered, canceled bool)) {
		var ctx context.Context
		ctx, cancelSecond = context.WithCancel(req.Context())
		r := new(try).trace(req.Clone(ctx))
		go func() {
			// Not tr itself, as it would take another old connection, or wait for
			// one if there is a limit.
			fresh := tr.Clone()
			fresh.MaxIdleConnsPerHost = -1
			resp, err := fresh.RoundTrip(r)
			won := err == nil && taken.CompareAndSwap(false, true)
			ended(won, req.Context().Err() != nil)
			if err == nil && !won {
				_ = resp.Body.Close()
				return
			}
			answers <- answer{resp, err}
			if won {
				cancelFirst()
			}
		}()
	}

	resp, err := tr.RoundTrip(first.trace(req.WithContext(firstCtx)))
	repeated := first.end()
	if err == nil && taken.CompareAndSwap(false, true) {
		if repeated {
			cancelSecond()
		}
		resp.Body = &cancelBody{resp.Body, cancelFirst}
		return resp, nil
	}
	if err == nil {
		_ = resp.Body.Close()
	}
	defer cancelFirst()
	if !repeated {
		return nil, err
	}
	a := <-answers
	if a.err != nil {
		cancelSecond()
		return nil, err
	}
	a.resp.Body = &cancelBody{a.resp.Body, cancelSecond}
	return a.resp, nil
}

// cancelBody ends the context of a request with its response.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// openSites has the sites with open connections. Its lock covers all of them,
// their connections and the requests on those.
type openSites struct {
	mu    sync.Mutex
	sites map[string]*openSite
}

type openSite struct {
	conns     map[*watchedConn]struct{}
	slowest   time.Duration // the longest that the site took to answer
	repeating bool          // a request was sent again and isn't answered yet
	pause     time.Time     // until then, no request is sent again
}

// silence is how long the site may be silent before a request is sent again.
func (s *openSite) silence() time.Duration {
	return min(max(2*s.slowest, minSilence), maxSilence)
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// watch keeps track of the connections that dial opens.
func (o *openSites) watch(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		site := o.sites[addr]
		if site == nil {
			site = &openSite{conns: map[*watchedConn]struct{}{}}
			if o.sites == nil {
				o.sites = map[string]*openSite{}
			}
			o.sites[addr] = site
		}
		now := time.Now()
		w := &watchedConn{Conn: conn, open: o, addr: addr, site: site, opened: now, heard: now}
		site.conns[w] = struct{}{}
		return w, nil
	}
}

// watchedConn is a connection that knows when the site last sent something.
type watchedConn struct {
	net.Conn
	open   *openSites
	addr   string
	site   *openSite
	opened time.Time
	heard  time.Time
	try    *try // what the connection is used for, nil if idle
}

func (c *watchedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.open.mu.Lock()
		defer c.open.mu.Unlock()
		c.heard = time.Now()
		if t := c.try; t != nil && !t.answered {
			t.answered = true
			if !t.once {
				c.site.slowest = max(c.site.slowest, c.heard.Sub(t.sent))
			}
		}
	}
	return n, err
}

func (c *watchedConn) Close() error {
	c.open.mu.Lock()
	delete(c.site.conns, c)
	if len(c.site.conns) == 0 && c.open.sites[c.addr] == c.site {
		delete(c.open.sites, c.addr)
	}
	c.open.mu.Unlock()
	return c.Conn.Close()
}

// try is a request on its way to a site.
type try struct {
	once     bool // must not be sent again
	conn     *watchedConn
	reused   bool
	sent     time.Time
	answered bool
	// repeat sends it again and calls ended when the site answered that first, or
	// didn't. It is nil if that is done or not wanted.
	repeat   func(ended func(answered, canceled bool))
	repeated bool
	timer    *time.Timer
}

func (t *try) trace(req *http.Request) *http.Request {
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if site, ok := info.Conn.(*siteConn); ok {
				if conn, ok := site.Conn.(*watchedConn); ok {
					t.start(conn, info.Reused)
				}
			}
		},
		PutIdleConn: func(error) {
			if t.conn == nil {
				return
			}
			t.conn.open.mu.Lock()
			defer t.conn.open.mu.Unlock()
			if t.conn.try == t {
				t.conn.try = nil
			}
		},
	}))
}

// start is called more than once if the transport finds a connection closed.
func (t *try) start(conn *watchedConn, reused bool) {
	conn.open.mu.Lock()
	defer conn.open.mu.Unlock()
	t.conn, t.reused, t.sent, t.answered = conn, reused, time.Now(), false
	conn.try = t
	if t.timer != nil {
		t.timer.Stop()
	}
	if t.waits() {
		t.timer = time.AfterFunc(conn.site.silence(), func() { t.check(conn.open) })
	}
}

// waits reports whether t may still have to be sent again.
func (t *try) waits() bool {
	return t.reused && !t.answered && t.repeat != nil
}

// check sends t again if the site seems to have lost its old connections.
func (t *try) check(open *openSites) {
	open.mu.Lock()
	defer open.mu.Unlock()
	if !t.waits() {
		return
	}
	site, silence, now := t.conn.site, t.conn.site.silence(), time.Now()
	// If the site answers on a connection that it would have lost too, it is
	// only slow.
	last := t.sent
	for c := range site.conns {
		if !c.opened.After(t.conn.heard) && c.heard.After(last) {
			last = c.heard
		}
	}
	due := last.Add(silence)
	if latest := t.sent.Add(maxSilence); latest.Before(due) {
		due = latest
	}
	if site.pause.After(due) {
		due = site.pause
	}
	if site.repeating {
		due = now.Add(silence)
	}
	if due.After(now) {
		t.timer.Reset(due.Sub(now))
		return
	}
	repeat := t.repeat
	t.repeat, t.repeated, site.repeating = nil, true, true
	sent := t.sent
	repeat(func(answered, canceled bool) { open.repeated(site, sent, answered, canceled) })
}

// repeated is called after a request that was sent at the given time was sent again.
func (o *openSites) repeated(site *openSite, sent time.Time, answered, canceled bool) {
	var lost []*watchedConn
	o.mu.Lock()
	site.repeating = false
	if answered {
		// The transport sends requests that wait on these again by itself.
		for c := range site.conns {
			if c.opened.Before(sent) && !c.heard.After(sent) && (c.try == nil || c.try.waits()) {
				lost = append(lost, c)
			}
		}
	} else if !canceled {
		site.pause = time.Now().Add(againPause)
	}
	o.mu.Unlock()
	for _, c := range lost {
		_ = c.Close()
	}
}

// end stops waiting and reports whether t was sent again.
func (t *try) end() bool {
	if t.conn == nil {
		return false
	}
	t.conn.open.mu.Lock()
	defer t.conn.open.mu.Unlock()
	t.repeat = nil
	if t.timer != nil {
		t.timer.Stop()
	}
	return t.repeated
}
