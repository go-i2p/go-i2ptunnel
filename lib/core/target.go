package i2ptunnel

import "github.com/go-i2p/i2pkeys"

// TargetName returns the address to dial for the target of a client tunnel.
// Names are left for the router to look up, and base64 destinations become
// their .b32.i2p address.
func TargetName(target string) string {
	if addr, err := i2pkeys.NewI2PAddrFromString(target); err == nil {
		return addr.Base32()
	}
	return target
}
