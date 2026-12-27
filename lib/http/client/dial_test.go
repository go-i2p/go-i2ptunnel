package httpclient

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
)

type fakeGarlic struct {
	known  map[string]error
	dialed []string
}

func (g *fakeGarlic) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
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
		{"name from the jump service", "new.i2p:80", []string{"new.i2p:80", "resolved.b32.i2p:80"}, 1, true},
		{"unknown name", "unknown.i2p:80", []string{"unknown.i2p:80"}, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, jumps := garlic(), 0
			_, err := DialI2P(context.Background(), g, func(addr string) string {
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
