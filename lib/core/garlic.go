package i2ptunnel

import (
	"strings"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/onramp"
)

// NewGarlicFromConfig creates a configured onramp.Garlic from a TunnelConfig
// and SAM bridge address. It sanitizes the name, creates the Garlic instance,
// and assigns the service keys if the tunnel has a persistent key. This helper
// eliminates the identical boilerplate repeated across all 12 tunnel
// constructors.
func NewGarlicFromConfig(config i2pconv.TunnelConfig, samAddr string) (*onramp.Garlic, error) {
	persistent := config.PersistentKey
	// SAMTunnel would ask for keys before the embedded SAM bridge runs, and
	// the session doesn't use them. It uses the keys from Garlic.Keys.
	config.PersistentKey = false
	_, options, err := config.SAMTunnel()
	if err != nil {
		return nil, err
	}
	name := strings.ReplaceAll(config.Name, " ", "_")
	garlic, err := onramp.NewGarlic(name, samAddr, options)
	if err != nil {
		return nil, err
	}
	if persistent {
		if garlic.ServiceKeys, err = garlic.Keys(); err != nil {
			_ = garlic.Close()
			return nil, err
		}
	}
	return garlic, nil
}
