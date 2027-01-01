package httpclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
	"github.com/go-i2p/i2pkeys"
)

// TestNeedsJump tests detection of hostnames requiring jump service resolution.
// Why: Correctly distinguishing resolvable vs unresolvable hostnames prevents
// unnecessary jump service queries and ensures base32 addresses are dialed directly.
func TestNeedsJump(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		// Hostnames that NEED jump resolution (human-readable .i2p)
		{"forum.i2p", true},
		{"stats.i2p", true},
		{"my-site.i2p", true},
		{"Forum.I2P", true},    // case insensitive
		{"STATS.I2P", true},    // all caps
		{"a.b.c.i2p", true},    // subdomain
		{"forum.i2p:80", true}, // with port

		// Hostnames that DON'T need jump resolution
		{"abc123def456.b32.i2p", false},  // base32 address
		{"ABC123DEF456.B32.I2P", false},  // base32 uppercase
		{"test.b32.i2p:8080", false},     // base32 with port
		{"example.com", false},           // clearnet
		{"localhost", false},             // local
		{"127.0.0.1", false},             // IP address
		{"", false},                      // empty
		{"not-i2p-at-all", false},        // no .i2p suffix
		{"forum.i2p.example.com", false}, // .i2p in middle
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got := NeedsJump(tt.host)
			if got != tt.want {
				t.Errorf("NeedsJump(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

// TestJumpServiceCreation tests NewJumpService constructor behavior.
// Why: Validates default values and parameter handling.
func TestJumpServiceCreation(t *testing.T) {
	t.Run("default URL when empty", func(t *testing.T) {
		js := NewJumpService(nil, "")
		if js.URL() != DefaultJumpServiceURL {
			t.Errorf("expected default URL %q, got %q", DefaultJumpServiceURL, js.URL())
		}
	})

	t.Run("custom URL", func(t *testing.T) {
		js := NewJumpService(nil, "http://custom.i2p/jump")
		if js.URL() != "http://custom.i2p/jump" {
			t.Errorf("expected custom URL, got %q", js.URL())
		}
	})

	t.Run("nil client uses default", func(t *testing.T) {
		js := NewJumpService(nil, "")
		if js.client == nil {
			t.Error("expected non-nil client")
		}
	})

	t.Run("custom client preserved", func(t *testing.T) {
		client := &http.Client{Timeout: 5 * time.Second}
		js := NewJumpService(client, "")
		if js.client != client {
			t.Error("expected custom client to be preserved")
		}
	})
}

// TestJumpServiceCache tests the TTL-based address cache.
// Why: Caching prevents redundant network queries and improves performance.
func TestJumpServiceCache(t *testing.T) {
	t.Run("cache hit", func(t *testing.T) {
		js := NewJumpService(nil, "")
		// Manually insert a cache entry
		js.putCache("forum.i2p", "resolved-destination")

		dest, ok := js.getCached("forum.i2p")
		if !ok {
			t.Error("expected cache hit")
		}
		if dest != "resolved-destination" {
			t.Errorf("expected 'resolved-destination', got %q", dest)
		}
	})

	t.Run("cache miss", func(t *testing.T) {
		js := NewJumpService(nil, "")
		_, ok := js.getCached("unknown.i2p")
		if ok {
			t.Error("expected cache miss for unknown entry")
		}
	})

	t.Run("cache expiry", func(t *testing.T) {
		js := NewJumpService(nil, "")
		js.SetCacheTTL(1 * time.Millisecond)
		js.putCache("expiring.i2p", "dest")

		// Wait for TTL to expire
		time.Sleep(5 * time.Millisecond)

		_, ok := js.getCached("expiring.i2p")
		if ok {
			t.Error("expected cache entry to be expired")
		}
	})

	t.Run("cache disabled with zero TTL", func(t *testing.T) {
		js := NewJumpService(nil, "")
		js.SetCacheTTL(0)
		js.putCache("nocache.i2p", "dest")

		if js.CacheSize() != 0 {
			t.Error("expected empty cache when TTL is zero")
		}
	})

	t.Run("cache disabled with negative TTL", func(t *testing.T) {
		js := NewJumpService(nil, "")
		js.SetCacheTTL(-1 * time.Second)
		js.putCache("nocache.i2p", "dest")

		if js.CacheSize() != 0 {
			t.Error("expected empty cache when TTL is negative")
		}
	})

	t.Run("clear cache", func(t *testing.T) {
		js := NewJumpService(nil, "")
		js.putCache("a.i2p", "dest-a")
		js.putCache("b.i2p", "dest-b")

		if js.CacheSize() != 2 {
			t.Errorf("expected 2 cache entries, got %d", js.CacheSize())
		}

		js.ClearCache()
		if js.CacheSize() != 0 {
			t.Error("expected empty cache after clear")
		}
	})

	t.Run("cache size", func(t *testing.T) {
		js := NewJumpService(nil, "")
		for i := range 10 {
			js.putCache(fmt.Sprintf("site%d.i2p", i), "dest")
		}
		if js.CacheSize() != 10 {
			t.Errorf("expected 10 entries, got %d", js.CacheSize())
		}
	})
}

// TestJumpServiceLookupWithRedirect tests jump service resolution via HTTP 302.
// Why: Many jump services respond with redirects to the resolved base32 address.
func TestJumpServiceLookupWithRedirect(t *testing.T) {
	// Create a mock jump service that returns a 302 redirect
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostname := r.URL.Query().Get("a")
		if hostname == "forum.i2p" {
			http.Redirect(w, r, "http://abc123def456.b32.i2p/", http.StatusFound)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer mockServer.Close()

	js := NewJumpService(mockServer.Client(), mockServer.URL)

	t.Run("successful redirect lookup", func(t *testing.T) {
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dest != "abc123def456.b32.i2p" {
			t.Errorf("expected 'abc123def456.b32.i2p', got %q", dest)
		}
	})

	t.Run("unknown hostname", func(t *testing.T) {
		_, err := js.Lookup("unknown.i2p")
		if err == nil {
			t.Error("expected error for unknown hostname")
		}
	})

	t.Run("cached result reused", func(t *testing.T) {
		js.ClearCache()
		// First lookup populates cache
		_, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("first lookup failed: %v", err)
		}
		if js.CacheSize() != 1 {
			t.Error("expected 1 cache entry after lookup")
		}
		// Second lookup should use cache (no HTTP request needed)
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("cached lookup failed: %v", err)
		}
		if dest != "abc123def456.b32.i2p" {
			t.Errorf("expected cached result, got %q", dest)
		}
	})
}

// TestJumpServiceLookupWithBody tests jump service that returns destination in body.
// Why: Some jump services respond with the destination as plain text or key=value.
func TestJumpServiceLookupWithBody(t *testing.T) {
	// Simulate a base64 I2P destination (516+ chars ending in AAAA)
	fakeDest := strings.Repeat("A", 512) + "AAAA"
	want := i2pkeys.I2PAddr(fakeDest).Base32()

	t.Run("key=value format", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hostname := r.URL.Query().Get("a")
			fmt.Fprintf(w, "%s=%s", hostname, fakeDest)
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dest != want {
			t.Errorf("expected destination, got %q", dest)
		}
	})

	t.Run("plain base64 format", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, fakeDest)
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dest != want {
			t.Errorf("expected destination, got %q", dest)
		}
	})

	t.Run("empty body returns error", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "")
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		_, err := js.Lookup("forum.i2p")
		if err == nil {
			t.Error("expected error for empty body")
		}
	})

	t.Run("html body with destination", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "<html><body>\n%s\n</body></html>", fakeDest)
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dest != want {
			t.Errorf("expected destination extracted from HTML")
		}
	})

	// What stats.i2p answers, without closing the connection. Most destinations
	// don't end with AAAA.
	t.Run("address helper link", func(t *testing.T) {
		newDest := strings.Repeat("A", 512) + "BQAEAAcAAA=="
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if encoding := r.Header.Get("Accept-Encoding"); encoding != "identity" {
				t.Errorf("asked for encoding %q", encoding)
			}
			link := "http://" + r.URL.Query().Get("a") + "/?i2paddresshelper=" + url.QueryEscape(newDest) + "#!sig%3dabc"
			fmt.Fprintf(w, `<html><head><title>Jump Results</title>
<meta http-equiv="Refresh" content="4; url=%s">
</head><body><b>Success!</b><p>
Redirecting you to <a href="%s">forum.i2p</a></body></html>`, link, link)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}))
		defer mockServer.Close()
		mockServer.Client().Timeout = 5 * time.Second

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		dest, err := js.Lookup("forum.i2p")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if want := i2pkeys.I2PAddr(newDest).Base32(); dest != want {
			t.Errorf("expected %q, got %q", want, dest)
		}
	})
}

// TestJumpServiceFallback tests lookups with several jump services.
// Why: A name must be found even if the first service doesn't know it, and a
// service that has no address must not be asked over and over.
func TestJumpServiceFallback(t *testing.T) {
	dest := strings.Repeat("A", 512) + "BQAEAAcAAA=="
	var asked []string
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
		switch r.URL.String() {
		case "/jump/first.i2p", "/cgi?a=second.i2p":
			fmt.Fprint(w, strings.Repeat("<!-- the page of reg.i2p is long -->\n", 500))
			fmt.Fprintf(w, `<a href="http://some.i2p/?i2paddresshelper=%s">`, dest)
		case "/jump/second.i2p":
			fmt.Fprint(w, "No such host is found")
		default:
			http.Error(w, "unknown", http.StatusNotFound)
		}
	}))
	defer mockServer.Close()
	js := NewJumpService(mockServer.Client(), mockServer.URL+"/jump/, "+mockServer.URL+"/cgi")

	tests := []struct {
		host  string
		found bool
		asked []string
	}{
		{"first.i2p", true, []string{"/jump/first.i2p"}},
		{"second.i2p", true, []string{"/jump/second.i2p", "/cgi?a=second.i2p"}},
		{"none.i2p", false, []string{"/jump/none.i2p", "/cgi?a=none.i2p"}},
		{"none.i2p", false, nil},
	}
	for _, tt := range tests {
		asked = nil
		got, err := js.Lookup(tt.host)
		if tt.found && got != i2pkeys.I2PAddr(dest).Base32() || tt.found != (err == nil) {
			t.Errorf("Lookup(%s) = %q, %v", tt.host, got, err)
		}
		if !slices.Equal(asked, tt.asked) {
			t.Errorf("Lookup(%s) asked %q, want %q", tt.host, asked, tt.asked)
		}
	}
}

// TestJumpServiceSlowFallback tests that the next service is asked if the first
// one doesn't answer.
// Why: A service that is down takes a minute to fail.
func TestJumpServiceSlowFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "down.i2p" {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			header := http.Header{"Location": {"http://abc123def456.b32.i2p/"}}
			return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: r}, nil
		})}
		start := time.Now()
		dest, err := NewJumpService(client, "http://down.i2p/jump/,http://up.i2p/jump/").Lookup("forum.i2p")
		if err != nil || dest != "abc123def456.b32.i2p" {
			t.Errorf("got %q, %v", dest, err)
		}
		if waited := time.Since(start); waited != nextJumpServiceDelay {
			t.Errorf("waited %s", waited)
		}
	})
}

// TestJumpServiceAskedAgain verifies that a request is repeated until
// jumpTimeout if it timed out or a b32 address wasn't found.
// Why: right after a start the first connection to a service often fails.
func TestJumpServiceAskedAgain(t *testing.T) {
	for _, test := range []struct {
		name, service string
		unresolved    bool
		failures      int
		took          time.Duration
		ok            bool
	}{
		{"second connection works", "slow.i2p", false, 1, 30*time.Second + jumpRetryDelay, true},
		{"service is down", "slow.i2p", false, 100, jumpTimeout, false},
		{"second lookup works", regHost, true, 1, jumpRetryDelay, true},
		{"service has an unknown name", "slow.i2p", true, 1, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				asked := 0
				client := &http.Client{Timeout: 30 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if asked++; asked <= test.failures {
						if test.unresolved {
							return nil, errors.New("Unable to resolve " + r.URL.Host)
						}
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					header := http.Header{"Location": {"http://abc123def456.b32.i2p/"}}
					return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: r}, nil
				})}
				start := time.Now()
				_, err := NewJumpService(client, "http://"+test.service+"/jump/").Lookup("forum.i2p")
				if (err == nil) != test.ok || time.Since(start) != test.took {
					t.Errorf("got error %v after %s", err, time.Since(start))
				}
			})
		})
	}
}

// TestJumpServiceEnoughAnswers verifies how long a lookup waits for a jump
// service once the other one has no address.
// Why: with one service down, each mistyped name loaded for a minute. A late
// address must still help the next try, and lists of a first start must get time.
func TestJumpServiceEnoughAnswers(t *testing.T) {
	const never = time.Hour
	for _, test := range []struct {
		name          string
		first, second time.Duration // until the services answer
		found         bool          // the first one has an address
		noLists       bool
		took          time.Duration
		foundLater    bool
	}{
		{"both answer", time.Second, time.Second, false, false, 2 * time.Second, false},
		{"first is down", never, time.Second, false, false, nextJumpServiceDelay + jumpAnswerTime, false},
		{"second is down", time.Second, never, false, false, time.Second + jumpAnswerTime, false},
		{"both are down", never, never, false, false, jumpTimeout, false},
		{"slow address", 12 * time.Second, time.Second, true, false, 12 * time.Second, true},
		{"late address", 25 * time.Second, time.Second, true, false, nextJumpServiceDelay + jumpAnswerTime, true},
		{"late address before the lists", 25 * time.Second, time.Second, true, true, 25 * time.Second, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			book := addressbook.New("")
			if test.noLists {
				book = addressbook.New(t.TempDir())
			}
			synctest.Test(t, func(t *testing.T) {
				var asked atomic.Int32
				client := &http.Client{Timeout: 30 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					asked.Add(1)
					wait := test.second
					if r.URL.Host == "first.i2p" {
						wait = test.first
					}
					select {
					case <-r.Context().Done():
						return nil, r.Context().Err()
					case <-time.After(wait):
					}
					if test.found && r.URL.Host == "first.i2p" {
						header := http.Header{"Location": {"http://abc123def456.b32.i2p/"}}
						return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: r}, nil
					}
					return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: r}, nil
				})}
				js := NewJumpService(client, "http://first.i2p/jump/,http://second.i2p/jump/")
				js.SetBook(book)
				start := time.Now()
				_, err := js.Lookup("forum.i2p")
				if took := time.Since(start); took != test.took {
					t.Errorf("took %s, want %s", took, test.took)
				}
				if inTime := test.found && test.first <= test.took; inTime != (err == nil) {
					t.Errorf("got error %v", err)
				}
				if test.took == jumpTimeout {
					return
				}
				before := asked.Load()
				start = time.Now()
				_, _ = js.Lookup("forum.i2p")
				if took := time.Since(start); took != 0 || asked.Load() != before {
					t.Errorf("the next try took %s and %d requests", took, asked.Load()-before)
				}
				time.Sleep(10 * time.Second)
				if _, err = js.Lookup("forum.i2p"); test.foundLater != (err == nil) {
					t.Errorf("got error %v after a late answer", err)
				}
				time.Sleep(jumpTimeout) // until all requests have ended
			})
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestJumpServiceLookupErrors tests error handling in the jump service client.
// Why: Network failures and invalid responses must be handled gracefully.
func TestJumpServiceLookupErrors(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		_, err := js.Lookup("forum.i2p")
		if err == nil {
			t.Error("expected error for server error response")
		}
		if !strings.Contains(err.Error(), "500") {
			t.Errorf("error should mention status code: %v", err)
		}
	})

	t.Run("redirect without location header", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusFound) // 302 without Location
		}))
		defer mockServer.Close()

		js := NewJumpService(mockServer.Client(), mockServer.URL)
		_, err := js.Lookup("forum.i2p")
		if err == nil {
			t.Error("expected error for redirect without Location")
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		// Use a URL that definitely won't connect
		js := NewJumpService(&http.Client{Timeout: 100 * time.Millisecond}, "http://127.0.0.1:1")
		_, err := js.Lookup("forum.i2p")
		if err == nil {
			t.Error("expected error for connection failure")
		}
	})
}

// TestParseDestinationFromBody tests the response body parser.
// Why: Jump services return destinations in various formats.
func TestParseDestinationFromBody(t *testing.T) {
	fakeDest := strings.Repeat("A", 512) + "AAAA"

	tests := []struct {
		name     string
		body     string
		hostname string
		want     string
	}{
		{
			name:     "key=value format",
			body:     "forum.i2p=" + fakeDest,
			hostname: "forum.i2p",
			want:     fakeDest,
		},
		{
			name:     "plain base64",
			body:     fakeDest,
			hostname: "forum.i2p",
			want:     fakeDest,
		},
		{
			name:     "with whitespace",
			body:     "  " + fakeDest + "  \n",
			hostname: "forum.i2p",
			want:     fakeDest,
		},
		{
			name:     "multi-line with destination",
			body:     "some header\n" + fakeDest + "\nsome footer",
			hostname: "forum.i2p",
			want:     fakeDest,
		},
		{
			name:     "empty body",
			body:     "",
			hostname: "forum.i2p",
			want:     "",
		},
		{
			name:     "no destination",
			body:     "error: hostname not found",
			hostname: "forum.i2p",
			want:     "",
		},
		{
			name:     "short base64 not a destination",
			body:     "shortAAAA",
			hostname: "forum.i2p",
			want:     "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDestinationFromBody(tt.body, tt.hostname)
			if got != tt.want {
				if len(got) > 50 {
					got = got[:50] + "..."
				}
				if len(tt.want) > 50 {
					t.Errorf("expected dest (truncated), got %q", got)
				} else {
					t.Errorf("expected %q, got %q", tt.want, got)
				}
			}
		})
	}
}

// TestIsI2PDestination tests I2P base64 destination validation.
// Why: Prevents treating random strings as valid destinations.
func TestIsI2PDestination(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want bool
	}{
		{"valid 516 char base64", strings.Repeat("A", 512) + "AAAA", true},
		{"valid with mixed base64 chars", strings.Repeat("abcABC012+/", 47) + strings.Repeat("B", 5) + "AAAA", true},
		{"too short", "shortAAAA", false},
		{"ends in AAAA but all A's", strings.Repeat("A", 516), true},
		{"empty", "", false},
		{"with spaces", strings.Repeat("A", 512) + " AAAA", false},
		{"with invalid chars", strings.Repeat("A", 510) + "!!AAAA", false},
		{"no AAAA suffix", strings.Repeat("B", 516), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isI2PDestination(tt.s)
			if got != tt.want {
				t.Errorf("isI2PDestination(%q...) = %v, want %v", truncate(tt.s, 30), got, tt.want)
			}
		})
	}
}

// TestExtractHostFromURL tests URL host extraction.
// Why: Jump service redirects include full URLs; we need just the host.
func TestExtractHostFromURL(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"http://abc.b32.i2p/", "abc.b32.i2p"},
		{"http://abc.b32.i2p:80/path", "abc.b32.i2p"},
		{"https://abc.b32.i2p/path?q=1", "abc.b32.i2p"},
		{"abc.b32.i2p/path", "abc.b32.i2p"},
		{"abc.b32.i2p", "abc.b32.i2p"},
		{"http://example.i2p", "example.i2p"},
	}

	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			got := extractHostFromURL(tt.url)
			if got != tt.want {
				t.Errorf("extractHostFromURL(%q) = %q, want %q", tt.url, got, tt.want)
			}
		})
	}
}

// TestStripPort tests port stripping from host strings.
// Why: Hostnames arrive with or without ports; normalization is needed for cache keys.
func TestStripPort(t *testing.T) {
	tests := []struct {
		host string
		want string
	}{
		{"forum.i2p:80", "forum.i2p"},
		{"forum.i2p", "forum.i2p"},
		{"127.0.0.1:8080", "127.0.0.1"},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got := stripPort(tt.host)
			if got != tt.want {
				t.Errorf("stripPort(%q) = %q, want %q", tt.host, got, tt.want)
			}
		})
	}
}

// TestResolveJump tests the resolveJump integration method on HTTPClient.
// Why: This is the actual code path used in DialContext — must handle all cases.
func TestResolveJump(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostname := r.URL.Query().Get("a")
		if hostname == "forum.i2p" {
			http.Redirect(w, r, "http://resolved.b32.i2p/", http.StatusFound)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer mockServer.Close()

	t.Run("resolves human-readable hostname", func(t *testing.T) {
		h := &HTTPClient{
			Jump: NewJumpService(mockServer.Client(), mockServer.URL),
		}
		result := h.resolveJump("forum.i2p:80")
		if result != "resolved.b32.i2p:80" {
			t.Errorf("expected 'resolved.b32.i2p:80', got %q", result)
		}
	})

	t.Run("passes through base32 address", func(t *testing.T) {
		h := &HTTPClient{
			Jump: NewJumpService(mockServer.Client(), mockServer.URL),
		}
		result := h.resolveJump("abc.b32.i2p:80")
		if result != "abc.b32.i2p:80" {
			t.Errorf("expected passthrough, got %q", result)
		}
	})

	t.Run("passes through clearnet address", func(t *testing.T) {
		h := &HTTPClient{
			Jump: NewJumpService(mockServer.Client(), mockServer.URL),
		}
		result := h.resolveJump("example.com:443")
		if result != "example.com:443" {
			t.Errorf("expected passthrough, got %q", result)
		}
	})

	t.Run("nil jump service passes through", func(t *testing.T) {
		h := &HTTPClient{Jump: nil}
		result := h.resolveJump("forum.i2p:80")
		if result != "forum.i2p:80" {
			t.Errorf("expected passthrough with nil jump, got %q", result)
		}
	})

	t.Run("failed lookup returns original", func(t *testing.T) {
		h := &HTTPClient{
			Jump: NewJumpService(mockServer.Client(), mockServer.URL),
		}
		result := h.resolveJump("unknown.i2p:80")
		// Should return original on failure (graceful degradation)
		if result != "unknown.i2p:80" {
			t.Errorf("expected original on failed lookup, got %q", result)
		}
	})

	t.Run("address without port", func(t *testing.T) {
		h := &HTTPClient{
			Jump: NewJumpService(mockServer.Client(), mockServer.URL),
		}
		result := h.resolveJump("forum.i2p")
		if result != "resolved.b32.i2p" {
			t.Errorf("expected 'resolved.b32.i2p', got %q", result)
		}
	})
}

// TestJumpServiceOptionsIntegration tests that jump service config flows
// through Options() and SetOptions() properly.
// Why: Users need to configure jump service URL via the standard options API.
func TestJumpServiceOptionsIntegration(t *testing.T) {
	config := newTestConfig("js-opts")
	client, err := NewHTTPClient(config, "127.0.0.1:7656")
	if err != nil {
		t.Fatalf("Failed to create client: %v", err)
	}
	defer client.Garlic.Close()

	t.Run("default jump service URL in options", func(t *testing.T) {
		opts := client.Options()
		if opts["jumpservice"] != DefaultJumpServiceURL {
			t.Errorf("expected default URL in options, got %q", opts["jumpservice"])
		}
	})

	t.Run("set custom jump service URL", func(t *testing.T) {
		err := client.SetOptions(map[string]string{
			"jumpservice": "http://custom.i2p/jump",
		})
		if err != nil {
			t.Fatalf("SetOptions failed: %v", err)
		}
		opts := client.Options()
		if opts["jumpservice"] != "http://custom.i2p/jump" {
			t.Errorf("expected custom URL, got %q", opts["jumpservice"])
		}
		if client.Book == nil || client.Jump.book != client.Book {
			t.Error("the jump service doesn't know the address book")
		}
	})

	t.Run("disable jump service with empty string", func(t *testing.T) {
		err := client.SetOptions(map[string]string{
			"jumpservice": "",
		})
		if err != nil {
			t.Fatalf("SetOptions failed: %v", err)
		}
		if client.Jump != nil {
			t.Error("expected jump service to be disabled")
		}
		opts := client.Options()
		if _, ok := opts["jumpservice"]; ok {
			t.Error("options should not include jumpservice when disabled")
		}
	})

	t.Run("re-enable jump service", func(t *testing.T) {
		err := client.SetOptions(map[string]string{
			"jumpservice": DefaultJumpServiceURL,
		})
		if err != nil {
			t.Fatalf("SetOptions failed: %v", err)
		}
		if client.Jump == nil {
			t.Error("expected jump service to be re-enabled")
		}
	})
}

// newTestConfig creates a minimal TunnelConfig for testing.
func newTestConfig(name string) i2pconv.TunnelConfig {
	return i2pconv.TunnelConfig{
		Name:      name,
		Type:      "httpclient",
		Port:      8118,
		Interface: "127.0.0.1",
	}
}

// truncate shortens a string for display in error messages.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
