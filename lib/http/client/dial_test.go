package httpclient

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
)

type fakeGarlic struct {
	mu     sync.Mutex
	known  map[string]error
	dialed []string
}

func (g *fakeGarlic) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dialed = append(g.dialed, addr)
	err, ok := g.known[addr]
	if !ok {
		err = errors.New("failed to resolve destination: Unable to resolve " + addr)
	}
	if err != nil {
		return nil, err
	}
	return &net.TCPConn{}, nil
}

// TestDialI2P verifies which names are looked up with the jump service.
// Why: when the jump service hangs, sites that the router knows must still load.
func TestDialI2P(t *testing.T) {
	garlic := func() *fakeGarlic {
		return &fakeGarlic{known: map[string]error{
			"known.i2p:80":        nil,
			"offline.i2p:80":      errors.New("connection attempt timed out"),
			"resolved.b32.i2p:80": nil,
			"list.b32.i2p:80":     nil,
		}}
	}
	for _, test := range []struct {
		name, addr string
		dialed     []string
		jumps      int
		ok         bool
	}{
		{"known name", "known.i2p:80", []string{"known.i2p:80"}, 0, true},
		{"known name of a site that is offline", "offline.i2p:80", []string{"offline.i2p:80"}, 0, false},
		{"name from the address book", "listed.i2p:80", []string{"listed.i2p:80", "list.b32.i2p:80"}, 0, true},
		{"name from the address book of a site that is offline", "listed-offline.i2p:80", []string{"listed-offline.i2p:80", "gone.b32.i2p:80"}, 0, false},
		{"name from the jump service", "new.i2p:80", []string{"new.i2p:80", "resolved.b32.i2p:80"}, 1, true},
		{"unknown name", "unknown.i2p:80", []string{"unknown.i2p:80", "unknown.i2p:80"}, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, jumps := garlic(), 0
			book := func(addr string) string {
				switch addr {
				case "listed.i2p:80", "known.i2p:80":
					return "list.b32.i2p:80"
				case "listed-offline.i2p:80":
					return "gone.b32.i2p:80"
				}
				return addr
			}
			_, err := DialI2P(context.Background(), g, book, func(addr string) string {
				jumps++
				if addr == "new.i2p:80" {
					return "resolved.b32.i2p:80"
				}
				return addr
			}, "tcp", test.addr)
			if (err == nil) != test.ok {
				t.Errorf("got error %v", err)
			}
			if !slices.Equal(g.dialed, test.dialed) || jumps != test.jumps {
				t.Errorf("dialed %v and asked the jump service %d times, want %v and %d", g.dialed, jumps, test.dialed, test.jumps)
			}
		})
	}
}

// TestDialI2PNameArrives verifies that a name is dialed once the router or the
// address book knows it.
// Why: right after the first start the address books are often there before the
// jump service answers.
func TestDialI2PNameArrives(t *testing.T) {
	for _, test := range []struct{ name, dialed string }{
		{"router", "new.i2p:80"},
		{"address book", "new.b32.i2p:80"},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				defer time.Sleep(time.Minute) // until the lookup has ended
				g := &fakeGarlic{known: map[string]error{}}
				start := time.Now()
				time.AfterFunc(3*time.Second, func() {
					g.mu.Lock()
					defer g.mu.Unlock()
					g.known[test.dialed] = nil
				})
				_, err := DialI2P(context.Background(), g, func(addr string) string {
					if time.Since(start) >= 3*time.Second {
						return test.dialed
					}
					return addr
				}, func(addr string) string {
					time.Sleep(30 * time.Second)
					return addr
				}, "tcp", "new.i2p:80")
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); took != 2*nameCheckInterval {
					t.Errorf("connected after %v", took)
				}
			})
		})
	}
}

// TestDialI2PNameArrivesLast verifies that the address book is asked once more
// when the jump service gives up.
func TestDialI2PNameArrivesLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &fakeGarlic{known: map[string]error{"list.b32.i2p:80": nil}}
		start := time.Now()
		_, err := DialI2P(context.Background(), g, func(addr string) string {
			if time.Since(start) >= 3*time.Second {
				return "list.b32.i2p:80"
			}
			return addr
		}, func(addr string) string {
			time.Sleep(3 * time.Second)
			return addr
		}, "tcp", "new.i2p:80")
		if err != nil {
			t.Error(err)
		}
	})
}

// TestDialI2PCanceled verifies that a lookup doesn't outlast its request.
func TestDialI2PCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer time.Sleep(time.Minute) // until the lookup has ended
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		_, err := DialI2P(ctx, &fakeGarlic{}, addressbook.New("").Resolve, func(addr string) string {
			time.Sleep(30 * time.Second)
			return addr
		}, "tcp", "new.i2p:80")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("got %v after %v", err, time.Since(start))
		}
	})
}
