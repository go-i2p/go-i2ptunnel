package i2ptunnel

import (
	"strings"
	"testing"

	"github.com/go-i2p/i2pkeys"
)

// TestTargetName verifies that names stay as they are and that destinations
// are dialed by their base32 address.
func TestTargetName(t *testing.T) {
	dest := strings.Repeat("A", 516)
	for target, want := range map[string]string{
		"":                "",
		"irc.postman.i2p": "irc.postman.i2p",
		dest:              i2pkeys.I2PAddr(dest).Base32(),
	} {
		if got := TargetName(target); got != want {
			t.Errorf("TargetName(%q) = %q, want %q", target, got, want)
		}
	}
}
