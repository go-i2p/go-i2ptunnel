package ircclient

import (
	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	"github.com/go-i2p/go-i2ptunnel/lib/core/validate"
	limitedlistener "github.com/go-i2p/go-limit"
)

// NewIRCClient creates a new IRC Client tunnel with the given configuration
func NewIRCClient(config i2pconv.TunnelConfig, samAddr string) (*IRCClient, error) {
	if err := validate.I2PAddress(config.Target); err != nil {
		return nil, err
	}
	garlic, err := i2ptunnel.NewGarlicFromConfig(config, samAddr)
	if err != nil {
		return nil, err
	}
	return &IRCClient{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig:    config,
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStopped,
			LimitedConfig: limitedlistener.LimitedConfig{
				MaxConns:  i2ptunnel.TunnelOptionsMaxConns(config.Tunnel, 1000),
				RateLimit: i2ptunnel.TunnelOptionsRateLimit(config.Tunnel, 100.0),
			},
		},
		Garlic: garlic,
		Config: DefaultIRCClientConfig(),
		done:   make(chan struct{}),
	}, nil
}
