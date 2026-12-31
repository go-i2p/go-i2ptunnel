package tcp

import (
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	i2ptunnel "github.com/go-i2p/go-i2ptunnel/lib/core"
	client "github.com/go-i2p/go-i2ptunnel/lib/tcp/client"
	server "github.com/go-i2p/go-i2ptunnel/lib/tcp/server"
)

func RandomOpenPort(n string) int {
	switch n {
	case "tcp", "tcp4", "tcp6":
		l, _ := net.Listen(n, ":0")
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	case "udp", "udp4", "udp6":
		l, _ := net.ListenPacket(n, ":0")
		defer l.Close()
		return l.LocalAddr().(*net.UDPAddr).Port
	}
	return 0
}

func RandomTCPPort() int {
	return RandomOpenPort("tcp")
}

func RandomUDPPort() int {
	return RandomOpenPort("udp")
}

// waitForStatus polls until the tunnel reaches want or the timeout elapses.
func waitForStatus(tunnel interface {
	Status() i2ptunnel.I2PTunnelStatus
}, want i2ptunnel.I2PTunnelStatus, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if tunnel.Status() == want {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return tunnel.Status() == want
}

func TestTCPTunnel(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test: needs a router with tunnels")
	}
	t.Log("Starting TCP tunnel test")

	sport := RandomTCPPort()
	t.Logf("Selected server port: %d", sport)

	// A TCP server tunnel forwards each inbound I2P connection to a local TCP
	// service (its Target). Stand up a local echo service so the tunnel has a
	// real destination to forward to, per the I2P TCP server tunnel spec.
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to start echo service: %v", err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				io.Copy(c, c)
			}(c)
		}
	}()

	// Setup server config
	t.Log("Setting up server configuration...")
	serverConfig := i2pconv.TunnelConfig{
		Name:      "tcpt-server",
		Type:      "tcpserver",
		Port:      sport,
		Interface: "127.0.0.1",
		Target:    echo.Addr().String(),
	}

	// Create and start server
	t.Log("Creating TCP server...")
	srv, err := server.NewTCPServer(serverConfig, "127.0.0.1:7656")
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}

	t.Log("Starting TCP server...")
	go func() {
		if err := srv.Start(); err != nil {
			t.Errorf("Server error: %v", err)
		}
	}()
	defer srv.Stop()
	cport := RandomTCPPort()
	t.Logf("Selected client port: %d", cport)

	t.Log("Waiting for server startup...")
	if !waitForStatus(srv, i2ptunnel.I2PTunnelStatusRunning, 30*time.Second) {
		t.Fatalf("Server tunnel never reached Running status (last error: %v)", srv.Error())
	}

	// Verify the server obtained an I2P address (requires PersistentKey or key provisioning)
	serverAddr := srv.Address()
	if serverAddr == "" {
		t.Skip("Skipping integration test: server has no I2P address (keys not provisioned)")
	}

	// Setup client config
	t.Log("Setting up client configuration...")
	clientConfig := i2pconv.TunnelConfig{
		Name:      "tcpt-client",
		Type:      "tcpclient",
		Port:      cport,
		Interface: "127.0.0.1",
		Target:    srv.Address(),
	}

	// Create and start client
	t.Log("Creating TCP client...")
	cli, err := client.NewTCPClient(clientConfig, "127.0.0.1:7656")
	if err != nil {
		t.Fatalf("Failed to create client: %v", err)
	}

	t.Log("Starting TCP client...")
	go func() {
		if err := cli.Start(); err != nil {
			t.Errorf("Client error: %v", err)
		}
	}()
	defer cli.Stop()

	t.Log("Waiting for client startup...")
	if !waitForStatus(cli, i2ptunnel.I2PTunnelStatusRunning, 30*time.Second) {
		t.Fatalf("Client tunnel never reached Running status (last error: %v)", cli.Error())
	}

	// Test data transfer
	testData := []byte("Hello I2P!")
	t.Log("Attempting to establish connection...")
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(cport)))
	if err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}
	defer conn.Close()
	t.Log("Connection established successfully")

	t.Logf("Writing test data: %q", testData)
	n, err := conn.Write(testData)
	if err != nil || n != len(testData) {
		t.Fatalf("Failed to write test data: %v", err)
	}
	t.Logf("Successfully wrote %d bytes", n)

	t.Log("Reading response...")
	buf := make([]byte, len(testData))
	n, err = conn.Read(buf)
	if err != nil {
		t.Fatalf("Failed to read test data: %v", err)
	}
	if n != len(testData) {
		t.Fatalf("Read wrong number of bytes: got %d, want %d", n, len(testData))
	}
	t.Logf("Successfully read %d bytes", n)

	if string(buf) != string(testData) {
		t.Errorf("Data mismatch: got %q, want %q", buf, testData)
	}
	t.Log("Test completed successfully")
}
