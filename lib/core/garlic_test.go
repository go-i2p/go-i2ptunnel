package i2ptunnel

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	i2pconv "github.com/go-i2p/go-i2ptunnel-config/i2pconv"
	"github.com/go-i2p/onramp"
)

// startTestSAM runs a SAM server that answers HELLO and DEST GENERATE.
func startTestSAM(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	encode := func(b []byte) string {
		return strings.NewReplacer("+", "-", "/", "~").Replace(base64.StdEncoding.EncodeToString(b))
	}
	destination := make([]byte, 391)
	copy(destination[384:], []byte{5, 0, 4, 0, 7, 0, 4})
	reply := fmt.Sprintf("DEST REPLY PUB=%s PRIV=%s\n",
		encode(destination), encode(append(destination, make([]byte, 288)...)))
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				lines := bufio.NewScanner(conn)
				for lines.Scan() {
					switch {
					case strings.HasPrefix(lines.Text(), "HELLO"):
						fmt.Fprint(conn, "HELLO REPLY RESULT=OK VERSION=3.3\n")
					case strings.HasPrefix(lines.Text(), "DEST GENERATE"):
						fmt.Fprint(conn, reply)
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// TestNewGarlicFromConfigPersistentKey verifies that a tunnel with a persistent
// key gets it from its own SAM bridge, and that it is the key of the session.
func TestNewGarlicFromConfigPersistentKey(t *testing.T) {
	keystore := onramp.I2P_KEYSTORE_PATH
	onramp.I2P_KEYSTORE_PATH = t.TempDir()
	t.Cleanup(func() { onramp.I2P_KEYSTORE_PATH = keystore })
	t.Chdir(t.TempDir())

	config := i2pconv.TunnelConfig{Name: "my site", Type: "httpserver", PersistentKey: true}
	garlic, err := NewGarlicFromConfig(config, startTestSAM(t))
	if err != nil {
		t.Fatal(err)
	}
	defer garlic.Close()

	if garlic.ServiceKeys == nil {
		t.Fatal("no service keys")
	}
	session, err := garlic.Keys()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := garlic.ServiceKeys.Addr().Base32(), session.Addr().Base32(); got != want {
		t.Errorf("address = %s, the session has %s", got, want)
	}
	if _, err := os.Stat("my site.keys"); err == nil {
		t.Error("stored keys that the session doesn't use")
	}
}

// TestNewGarlicFromConfigTransient verifies that a tunnel without a persistent
// key has no service keys before it starts.
func TestNewGarlicFromConfigTransient(t *testing.T) {
	garlic, err := NewGarlicFromConfig(i2pconv.TunnelConfig{Name: "client", Type: "httpclient"}, startTestSAM(t))
	if err != nil {
		t.Fatal(err)
	}
	defer garlic.Close()
	if garlic.ServiceKeys != nil {
		t.Error("unexpected service keys")
	}
}
