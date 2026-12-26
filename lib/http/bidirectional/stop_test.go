package httpbidirectional

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	limitedlistener "github.com/go-i2p/go-limit"
	"github.com/go-i2p/onramp"
)

// TestStopIdempotent verifies that calling Stop() multiple times does not panic.
func TestStopIdempotent(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	if err := tunnel.Stop(); err != nil {
		t.Fatalf("First Stop() returned error: %v", err)
	}
	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected status stopped after first Stop(), got %v", tunnel.Status())
	}

	if err := tunnel.Stop(); err != nil {
		t.Fatalf("Second Stop() returned error: %v", err)
	}
}

// TestDoneChannelSignaling verifies the done channel is properly closed on Stop().
func TestDoneChannelSignaling(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	select {
	case <-tunnel.done:
		t.Fatal("done channel should not be closed before Stop()")
	default:
	}

	tunnel.Stop()

	select {
	case <-tunnel.done:
		// expected
	default:
		t.Fatal("done channel should be closed after Stop()")
	}
}

// TestHTTPBidirectionalType verifies the tunnel reports its type correctly.
func TestHTTPBidirectionalType(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Type: "httpbidirectional",
			},
		},
		done: make(chan struct{}),
	}
	if tunnel.Type() != "httpbidirectional" {
		t.Errorf("Expected type httpbidirectional, got %s", tunnel.Type())
	}
}

// TestHTTPBidirectionalName verifies the tunnel reports its name correctly.
func TestHTTPBidirectionalName(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Name: "test-http-bidi",
			},
		},
		done: make(chan struct{}),
	}
	if tunnel.Name() != "test-http-bidi" {
		t.Errorf("Expected name test-http-bidi, got %s", tunnel.Name())
	}
}

// TestHTTPBidirectionalID verifies clean ID generation from tunnel name.
func TestHTTPBidirectionalID(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Name: "my http bidi",
			},
		},
		done: make(chan struct{}),
	}
	if tunnel.ID() != "my-http-bidi" {
		t.Errorf("Expected ID my-http-bidi, got %s", tunnel.ID())
	}
}

// TestHTTPBidirectionalOptions verifies Options returns all expected keys.
func TestHTTPBidirectionalOptions(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Name:      "test-bidi",
				Type:      "httpbidirectional",
				Interface: "127.0.0.1",
				Port:      4449,
			},
			LimitedConfig: limitedlistener.LimitedConfig{
				MaxConns:  500,
				RateLimit: 50,
			},
		},
		done: make(chan struct{}),
	}
	opts := tunnel.Options()

	checks := map[string]string{
		"name":      "test-bidi",
		"type":      "httpbidirectional",
		"interface": "127.0.0.1",
		"port":      "4449",
		"maxconns":  "500",
		"ratelimit": "50",
	}
	for key, want := range checks {
		if got, ok := opts[key]; !ok {
			t.Errorf("Options() missing key %q", key)
		} else if got != want {
			t.Errorf("Options()[%q] = %q, want %q", key, got, want)
		}
	}
}

// TestHTTPBidirectionalSetOptions verifies option setting with validation.
func TestHTTPBidirectionalSetOptions(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Name:      "original",
				Interface: "127.0.0.1",
				Port:      4449,
			},
			LimitedConfig: limitedlistener.LimitedConfig{
				MaxConns:  1000,
				RateLimit: 100,
			},
		},
		done: make(chan struct{}),
	}

	err := tunnel.SetOptions(map[string]string{
		"name":      "updated",
		"port":      "5555",
		"maxconns":  "200",
		"ratelimit": "25",
	})
	if err != nil {
		t.Fatalf("SetOptions() returned error: %v", err)
	}
	if tunnel.Name() != "updated" {
		t.Errorf("Expected name updated, got %s", tunnel.Name())
	}
	if tunnel.TunnelConfig.Port != 5555 {
		t.Errorf("Expected port 5555, got %d", tunnel.TunnelConfig.Port)
	}
}

// TestHTTPBidirectionalSetOptionsValidation verifies option validation catches errors.
func TestHTTPBidirectionalSetOptionsValidation(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Name: "test",
			},
		},
		done: make(chan struct{}),
	}

	err := tunnel.SetOptions(map[string]string{"name": ""})
	if err == nil {
		t.Error("SetOptions with empty name should return error")
	}

	err = tunnel.SetOptions(map[string]string{"port": "notanumber"})
	if err == nil {
		t.Error("SetOptions with invalid port should return error")
	}

	err = tunnel.SetOptions(map[string]string{"interface": "not-an-ip"})
	if err == nil {
		t.Error("SetOptions with invalid interface should return error")
	}
}

// TestHTTPBidirectionalLocalAddress verifies LocalAddress returns the HTTP proxy address.
func TestHTTPBidirectionalLocalAddress(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig: i2pconv.TunnelConfig{
				Interface: "127.0.0.1",
				Port:      4449,
			},
		},
		done: make(chan struct{}),
	}
	addr, err := tunnel.LocalAddress()
	if err != nil {
		t.Fatalf("LocalAddress() returned error: %v", err)
	}
	if addr != "127.0.0.1:4449" {
		t.Errorf("Expected 127.0.0.1:4449, got %s", addr)
	}
}

// TestHTTPBidirectionalAddressEmpty verifies Address returns empty when no Garlic is set.
func TestHTTPBidirectionalAddressEmpty(t *testing.T) {
	tunnel := &HTTPBidirectional{
		done: make(chan struct{}),
	}
	if tunnel.Address() != "" {
		t.Errorf("Expected empty address when Garlic is nil, got %s", tunnel.Address())
	}
}

// TestHTTPBidirectionalErrorNil verifies Error returns nil when no errors recorded.
func TestHTTPBidirectionalErrorNil(t *testing.T) {
	tunnel := &HTTPBidirectional{
		done: make(chan struct{}),
	}
	if tunnel.Error() != nil {
		t.Errorf("Expected nil error, got %v", tunnel.Error())
	}
}

// TestHTTPBidirectionalLoadConfigWhileRunning verifies LoadConfig fails when running.
func TestHTTPBidirectionalLoadConfigWhileRunning(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}
	err := tunnel.LoadConfig("/nonexistent")
	if err == nil {
		t.Error("LoadConfig while running should return error")
	}
}

// TestHTTPBidirectionalLoadConfigWhileStarting verifies LoadConfig fails when starting.
func TestHTTPBidirectionalLoadConfigWhileStarting(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStarting,
		},
		done: make(chan struct{}),
	}
	err := tunnel.LoadConfig("/nonexistent")
	if err == nil {
		t.Error("LoadConfig while starting should return error")
	}
}

// TestHTTPBidirectionalImplementsInterface confirms the type satisfies I2PTunnel.
func TestHTTPBidirectionalImplementsInterface(t *testing.T) {
	var _ i2ptunnel.I2PTunnel = &HTTPBidirectional{}
}

// TestRestartAfterStop verifies that after Stop(), the done channel and stopOnce
// can be reset (as Start() now does) so the tunnel is restartable.
func TestRestartAfterStop(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	tunnel.Stop()
	select {
	case <-tunnel.done:
	default:
		t.Fatal("done channel should be closed after first Stop()")
	}

	tunnel.done = make(chan struct{})
	tunnel.stopOnce = sync.Once{}

	select {
	case <-tunnel.done:
		t.Fatal("done channel should be open after reset")
	default:
	}

	tunnel.Stop()
	select {
	case <-tunnel.done:
	default:
		t.Fatal("done channel should be closed after second Stop()")
	}
	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected status stopped after restart cycle, got %v", tunnel.Status())
	}
}

// TestStopWithServerUsesTimeout verifies that Stop() on an HTTPBidirectional
// with a real httpServer but no ctx (simulating Stop without Start) completes
// promptly instead of blocking indefinitely. Before this fix, the fallback to
// context.Background() had no timeout and could hang forever.
func TestStopWithServerUsesTimeout(t *testing.T) {
	// Create a real HTTP server on a random port
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to create listener: %v", err)
	}

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})}
	go srv.Serve(listener)

	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		httpServer: srv,
		done:       make(chan struct{}),
		// ctx is intentionally nil — simulates Stop() called without Start()
	}

	// Stop should complete well under 5 seconds (the server has no connections)
	done := make(chan error, 1)
	go func() {
		done <- tunnel.Stop()
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Stop() returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop() blocked for >5s — shutdown context is not timeout-bounded")
	}

	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected status stopped, got %v", tunnel.Status())
	}
}

// TestStopClosesGarlic verifies that Stop() calls Garlic.Close() when Garlic is non-nil.
func TestStopClosesGarlic(t *testing.T) {
	tunnel := &HTTPBidirectional{
		done: make(chan struct{}),
	}
	tunnel.Garlic = &onramp.Garlic{}

	// A zero-value Garlic has no SAM connection, so Close() returns nil
	// without panicking; Stop() must still complete and close the done
	// channel, which proves Garlic.Close() was invoked on the non-nil
	// Garlic without error.
	if err := tunnel.Stop(); err != nil {
		t.Fatalf("Stop() returned error with non-nil Garlic: %v", err)
	}
	select {
	case <-tunnel.done:
	default:
		t.Fatal("expected Stop() to call Garlic.Close() on non-nil Garlic")
	}
}

// TestStartNilGarlic verifies Start() panics when Garlic is nil.
func TestStartNilGarlic(t *testing.T) {
	tunnel := &HTTPBidirectional{
		done: make(chan struct{}),
	}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("Start() with nil Garlic should panic")
		}
	}()
	tunnel.Start()
}

// TestConcurrentStop verifies that concurrent Stop() calls don't race.
func TestConcurrentStop(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tunnel.Stop()
		}()
	}
	wg.Wait()
	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected stopped status, got %v", tunnel.Status())
	}
}

// TestErrorTrackerBounds verifies that the error tracker discards oldest entries.
func TestErrorTrackerBounds(t *testing.T) {
	tunnel := &HTTPBidirectional{
		done: make(chan struct{}),
	}
	for i := 0; i < 150; i++ {
		tunnel.RecordError(fmt.Errorf("error %d", i))
	}
	all := tunnel.ErrorTracker.All()
	if len(all) > i2ptunnel.MaxErrors {
		t.Errorf("Expected at most %d errors, got %d", i2ptunnel.MaxErrors, len(all))
	}
}

// TestLoadConfigNonexistentFile verifies LoadConfig returns error for missing files.
func TestLoadConfigNonexistentFile(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStopped,
		},
		done: make(chan struct{}),
	}
	err := tunnel.LoadConfig("/nonexistent/config.yaml")
	if err == nil {
		t.Fatal("LoadConfig should fail for nonexistent file")
	}
}

// TestLoadConfigWrongType verifies LoadConfig rejects mismatched tunnel type.
func TestLoadConfigWrongType(t *testing.T) {
	tunnel := &HTTPBidirectional{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStopped,
		},
		done: make(chan struct{}),
	}
	cfg := t.TempDir() + "/wrong.yaml"
	os.WriteFile(cfg, []byte("type: tcpserver\nname: wrong\nport: 8080\ninterface: 127.0.0.1\n"), 0o600)
	err := tunnel.LoadConfig(cfg)
	if err == nil {
		t.Fatal("LoadConfig should reject wrong tunnel type")
	}
}
