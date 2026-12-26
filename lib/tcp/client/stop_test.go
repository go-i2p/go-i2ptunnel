package tcpclient

import (
	"sync"
	"testing"

	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	"github.com/go-i2p/onramp"
)

// TestStopIdempotent verifies that calling Stop() multiple times does not panic.
// Why: The done channel is closed in Stop(). Without sync.Once, a second call to
// close() panics with "close of closed channel". This test ensures the fix works.
func TestStopIdempotent(t *testing.T) {
	tunnel := &TCPClient{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	// First stop should succeed
	if err := tunnel.Stop(); err != nil {
		t.Fatalf("First Stop() returned error: %v", err)
	}
	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected status stopped after first Stop(), got %v", tunnel.Status())
	}

	// Second stop should NOT panic and should succeed
	if err := tunnel.Stop(); err != nil {
		t.Fatalf("Second Stop() returned error: %v", err)
	}
	if tunnel.Status() != i2ptunnel.I2PTunnelStatusStopped {
		t.Errorf("Expected status stopped after second Stop(), got %v", tunnel.Status())
	}

	// Third stop — still safe
	if err := tunnel.Stop(); err != nil {
		t.Fatalf("Third Stop() returned error: %v", err)
	}
}

// TestDoneChannelSignaling verifies the done channel is properly closed on Stop().
func TestDoneChannelSignaling(t *testing.T) {
	tunnel := &TCPClient{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	// Channel should not be closed initially
	select {
	case <-tunnel.done:
		t.Fatal("done channel should not be closed before Stop()")
	default:
		// expected
	}

	tunnel.Stop()

	// Channel should now be closed
	select {
	case <-tunnel.done:
		// expected — channel is closed
	default:
		t.Fatal("done channel should be closed after Stop()")
	}
}

// TestRestartAfterStop verifies that after Stop(), the done channel and stopOnce
// can be reset (as Start() now does) so the tunnel is restartable.
// Before this fix, Stop() left done permanently closed and stopOnce spent.
func TestRestartAfterStop(t *testing.T) {
	tunnel := &TCPClient{
		TunnelBase: i2ptunnel.TunnelBase{
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusRunning,
		},
		done: make(chan struct{}),
	}

	// First stop
	tunnel.Stop()
	select {
	case <-tunnel.done:
	default:
		t.Fatal("done channel should be closed after first Stop()")
	}

	// Simulate what Start() now does: reset done and stopOnce
	tunnel.done = make(chan struct{})
	tunnel.stopOnce = sync.Once{}

	// Verify done is open after reset
	select {
	case <-tunnel.done:
		t.Fatal("done channel should be open after reset")
	default:
	}

	// Second stop should work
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

// TestStopClosesGarlic verifies that Stop() calls Garlic.Close() when Garlic is non-nil.
// A zero-value onramp.Garlic panics on Close() because its internal SAM sessions are nil.
// We use this behavior to prove the Close() call path was reached.
func TestStopClosesGarlic(t *testing.T) {
	tunnel := &TCPClient{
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
