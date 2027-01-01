package httpclient

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/elazarl/goproxy"
)

// restartingSite answers after the time given by think. After a restart it
// ignores what arrives on older connections.
type restartingSite struct {
	think func(path string) time.Duration
	limit int // of connections that the proxy uses

	mu       sync.Mutex
	refuses  bool
	restarts int
	dials    int
	requests map[string]int
}

func (s *restartingSite) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dials++
	if s.refuses {
		return nil, syscall.ECONNREFUSED
	}
	go s.serve(server, s.restarts)
	return client, nil
}

func (s *restartingSite) serve(conn net.Conn, restarts int) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(r)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		s.mu.Lock()
		lost := s.restarts != restarts
		if !lost {
			s.requests[req.URL.Path]++
		}
		s.mu.Unlock()
		if lost {
			continue
		}
		if s.think != nil {
			time.Sleep(s.think(req.URL.Path))
		}
		if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(req.URL.Path), req.URL.Path); err != nil {
			return
		}
	}
}

func (s *restartingSite) restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restarts++
}

func (s *restartingSite) count(path string) (requests, dials int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[path], s.dials
}

// testAgain runs f in virtual time. get sends a request and returns how long the
// answer took.
func testAgain(t *testing.T, sites map[string]*restartingSite, f func(t *testing.T, get func(ctx context.Context, method, url string) (time.Duration, error))) {
	synctest.Test(t, func(t *testing.T) {
		proxy := goproxy.NewProxyHttpServer()
		for _, site := range sites {
			site.requests = map[string]int{}
			proxy.Tr.MaxConnsPerHost = site.limit
		}
		proxy.Tr.Proxy = nil
		proxy.Tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return sites[strings.TrimSuffix(addr, ":80")].dial(ctx, network, addr)
		}
		reuseConnections(proxy)
		f(t, func(ctx context.Context, method, url string) (time.Duration, error) {
			start := time.Now()
			var content io.Reader
			if method == http.MethodPost {
				content = strings.NewReader("data")
			}
			req, _ := http.NewRequestWithContext(ctx, method, url, content)
			resp, err := roundTripAgain(proxy.Tr, req)
			if err != nil {
				return time.Since(start), err
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err == nil && string(body) != req.URL.Path {
				err = fmt.Errorf("got %q", body)
			}
			return time.Since(start), err
		})
		proxy.Tr.CloseIdleConnections()
		time.Sleep(2 * time.Hour) // the test fails if a goroutine is left
	})
}

// atOnce loads n files of a site at the same time and returns the longest time.
func atOnce(t *testing.T, n int, url string, get func(ctx context.Context, method, url string) (time.Duration, error)) time.Duration {
	t.Helper()
	start := time.Now()
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if _, err := get(t.Context(), http.MethodGet, fmt.Sprintf("%s/%d", url, i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	return time.Since(start)
}

// TestRoundTripAgain_Restart verifies that a site that lost its connections
// answers soon, also if the proxy may not open more connections, that it costs
// only one more connection, and that connections to other sites stay open.
func TestRoundTripAgain_Restart(t *testing.T) {
	second := func(string) time.Duration { return time.Second }
	for _, limit := range []int{0, 10} {
		site, other := &restartingSite{think: second, limit: limit}, &restartingSite{think: second, limit: limit}
		testAgain(t, map[string]*restartingSite{"site.i2p": site, "other.i2p": other}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
			atOnce(t, 10, "http://site.i2p", get)
			atOnce(t, 10, "http://other.i2p", get)

			site.restart()
			took, err := get(t.Context(), http.MethodGet, "http://site.i2p/page")
			if err != nil || took > minSilence+time.Second {
				t.Errorf("limit %d: page after a restart: %v, error %v", limit, took, err)
			}
			if took := atOnce(t, 10, "http://site.i2p", get); took > time.Second {
				t.Errorf("limit %d: files of the page took %v, want no more waiting", limit, took)
			}
			if _, dials := site.count(""); dials != 21 {
				t.Errorf("limit %d: %d connections, want 10 before and 11 after the restart", limit, dials)
			}

			site.restart()
			if took := atOnce(t, 10, "http://site.i2p", get); took > minSilence+2*time.Second {
				t.Errorf("limit %d: 10 files right after a restart took %v, want one wait for all", limit, took)
			}

			atOnce(t, 10, "http://other.i2p", get)
			if _, dials := other.count(""); dials != 10 {
				t.Errorf("limit %d: %d connections to the other site, want the first 10", limit, dials)
			}
		})
	}
}

// TestRoundTripAgain_Refused verifies that a site that doesn't want more
// connections gets one a minute, however many requests wait.
func TestRoundTripAgain_Refused(t *testing.T) {
	site := &restartingSite{}
	testAgain(t, map[string]*restartingSite{"site.i2p": site}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
		atOnce(t, 10, "http://site.i2p", get)
		synctest.Wait() // for connections that no request needed in the end
		_, before := site.count("")
		site.restart()
		site.refuses = true
		ctx, cancel := context.WithTimeout(t.Context(), minSilence+againPause+10*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for range before {
			wg.Go(func() { _, _ = get(ctx, http.MethodGet, "http://site.i2p/page") })
		}
		wg.Wait()
		if _, dials := site.count(""); dials != before+2 {
			t.Errorf("%d more connections, want 2", dials-before)
		}
	})
}

// TestRoundTripAgain_Slow verifies that sites that are only slow get requests once.
func TestRoundTripAgain_Slow(t *testing.T) {
	for _, slow := range []time.Duration{4 * time.Second, 14 * time.Second} {
		site := &restartingSite{think: func(string) time.Duration { return slow }}
		testAgain(t, map[string]*restartingSite{"site.i2p": site}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
			for range 3 {
				atOnce(t, 10, "http://site.i2p", get)
			}
			if requests, _ := site.count("/0"); requests != 3 {
				t.Errorf("a site that needs %v got %d requests, want 3", slow, requests)
			}
		})
	}

	// It answers other requests on connections that are as old.
	site := &restartingSite{think: func(path string) time.Duration {
		if path == "/slow" {
			return 12 * time.Second
		}
		return time.Second
	}}
	testAgain(t, map[string]*restartingSite{"site.i2p": site}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
		atOnce(t, 5, "http://site.i2p", get)
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = get(t.Context(), http.MethodGet, "http://site.i2p/slow") })
		for range 10 {
			atOnce(t, 4, "http://site.i2p", get)
		}
		wg.Wait()
		if requests, _ := site.count("/slow"); requests != 1 {
			t.Errorf("a slow page of a busy site was requested %d times", requests)
		}
	})
}

// TestRoundTripAgain_BothAnswer verifies that one answer arrives whole when the
// other comes a little earlier, at the same time or later.
func TestRoundTripAgain_BothAnswer(t *testing.T) {
	for _, diff := range []time.Duration{-time.Second, -time.Millisecond, 0, time.Millisecond, time.Second} {
		var mu sync.Mutex
		first := true
		site := &restartingSite{think: func(path string) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			if path == "/slow" && first {
				first = false
				return minSilence + 2*time.Second + diff
			}
			return 2 * time.Second
		}}
		testAgain(t, map[string]*restartingSite{"site.i2p": site}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
			atOnce(t, 1, "http://site.i2p", get)
			took, err := get(t.Context(), http.MethodGet, "http://site.i2p/slow")
			if want := minSilence + 2*time.Second + min(diff, 0); err != nil || took != want {
				t.Errorf("%v: took %v, want %v, error %v", diff, took, want, err)
			}
			if requests, _ := site.count("/slow"); requests != 2 {
				t.Errorf("%v: %d requests, want 2", diff, requests)
			}
		})
	}
}

// TestRoundTripAgain_Ends verifies that a POST is sent once, and that nothing is
// left of a request that the browser gave up on.
func TestRoundTripAgain_Ends(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, wait := range []time.Duration{minSilence - time.Second, minSilence, minSilence + time.Second, time.Minute} {
			site := &restartingSite{}
			testAgain(t, map[string]*restartingSite{"site.i2p": site}, func(t *testing.T, get func(context.Context, string, string) (time.Duration, error)) {
				atOnce(t, 1, "http://site.i2p", get)
				site.think = func(string) time.Duration { return time.Hour }
				ctx, cancel := context.WithTimeout(t.Context(), wait)
				defer cancel()
				if took, err := get(ctx, method, "http://site.i2p/hangs"); err == nil || took != wait {
					t.Errorf("%s ended after %v with error %v, want %v", method, took, err, wait)
				}
				if requests, _ := site.count("/hangs"); method == http.MethodPost && requests != 1 {
					t.Errorf("POST was sent %d times", requests)
				}
			})
		}
	}
}
