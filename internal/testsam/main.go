// Command testsam is a SAM bridge without a router, for the tests. It can
// create keys, but not connect to anything. Without a SAM bridge every test that
// creates a tunnel starts a router, which downloads peers from the reseed servers.
package main

import (
	"context"
	"log"
	"net"

	"github.com/go-i2p/go-sam-bridge/lib/embedding"
)

func main() {
	// The bridge only starts a router when the I2CP port is free.
	i2cp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	bridge, err := embedding.New(
		embedding.WithListenAddr("127.0.0.1:7656"),
		embedding.WithI2CPAddr(i2cp.Addr().String()),
		embedding.WithDatagramPort(0),
	)
	if err != nil {
		log.Fatal(err)
	}
	if err := bridge.Start(context.Background()); err != nil {
		log.Fatal(err)
	}
	select {}
}
