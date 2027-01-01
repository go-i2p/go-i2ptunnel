package controller

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenEarlyPorts verifies that only the HTTP proxies that start by
// themselves get their port early, no matter which other tunnels there are.
func TestOpenEarlyPorts(t *testing.T) {
	directory := t.TempDir()
	address := make(map[string]string)
	for _, tunnel := range []struct{ name, kind, start string }{
		{"a-irc", "ircclient", "true"},
		{"manual", "httpclient", "false"},
		{"proxy", "httpclient", "true"},
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address[tunnel.name] = listener.Addr().String()
		config := fmt.Sprintf("tunnels:\n  %s:\n    name: %s\n    type: %s\n    interface: 127.0.0.1\n    port: %d\n    options:\n      startOnLoad: %s\n",
			tunnel.name, tunnel.name, tunnel.kind, listener.Addr().(*net.TCPAddr).Port, tunnel.start)
		_ = listener.Close()
		if err := os.WriteFile(filepath.Join(directory, tunnel.name+".yaml"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "broken.yaml"), []byte(":"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}

	ports := openEarlyPorts(files, directory)
	if len(ports) != 1 || ports["proxy.yaml"] == nil {
		t.Fatalf("got the ports %v", ports)
	}
	for name, a := range address {
		conn, err := net.Dial("tcp", a)
		if err == nil {
			_ = conn.Close()
		}
		if open := err == nil; open != (name == "proxy") {
			t.Errorf("the port of %s: open is %v", name, open)
		}
	}
	if err := ports["proxy.yaml"].Close(); err != nil {
		t.Error(err)
	}
}
