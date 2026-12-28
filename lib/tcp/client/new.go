package tcpclient

import (
	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	"github.com/go-i2p/go-i2ptunnel/lib/core/validate"
)

// NewTCPClient creates a new TCP Client tunnel with the given configuration
func NewTCPClient(config i2pconv.TunnelConfig, samAddr string) (*TCPClient, error) {
	if err := validate.I2PAddress(config.Target); err != nil {
		return nil, err
	}
	garlic, err := i2ptunnel.NewGarlicFromConfig(config, samAddr)
	if err != nil {
		return nil, err
	}
	return &TCPClient{
		TunnelBase: i2ptunnel.TunnelBase{
			TunnelConfig:    config,
			I2PTunnelStatus: i2ptunnel.I2PTunnelStatusStopped,
		},
		Garlic:      garlic,
		done:        make(chan struct{}),
		dialTimeout: defaultDialTimeout,
	}, nil
}
