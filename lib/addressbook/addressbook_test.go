package addressbook

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-i2p/i2pkeys"
)

// destination returns a destination in base64 and its b32 address.
func destination(t *testing.T, seed byte) (dest, b32 string) {
	t.Helper()
	data := make([]byte, 387)
	data[0] = seed
	dest = strings.NewReplacer("+", "-", "/", "~").Replace(base64.StdEncoding.EncodeToString(data))
	addr, err := i2pkeys.NewI2PAddrFromString(dest)
	if err != nil {
		t.Fatal(err)
	}
	return dest, addr.Base32()
}

// newBook returns an address book that subscribes to urls.
func newBook(t *testing.T, urls ...string) *Book {
	t.Helper()
	b := New(t.TempDir())
	if err := os.WriteFile(filepath.Join(b.dir, subscriptionsFile), []byte(strings.Join(urls, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

func anyDue(b *Book) bool {
	return slices.ContainsFunc(b.subscriptions(), b.due)
}

// makeDue makes a downloaded list old enough for the next download.
func makeDue(t *testing.T, b *Book, url string) {
	t.Helper()
	old := time.Now().Add(-UpdateInterval)
	if err := os.Chtimes(b.listFile(url), old, old); err != nil {
		t.Fatal(err)
	}
}

// TestUpdate verifies the order of the lists and that only valid names are
// taken, without a restart.
func TestUpdate(t *testing.T) {
	dest1, addr1 := destination(t, 1)
	dest2, addr2 := destination(t, 2)
	lists := map[string]string{
		"/1": "# comment\r\nboth.i2p=" + dest1 + "#!date=1700000000\r\nbroken.i2p=AAAA\nexample.com=" + dest1 +
			"\nabc.b32.i2p=" + dest1 + "\n..i2p=" + dest1 + "\n",
		"/2": "both.i2p=" + dest2 + "\nsecond.i2p=" + dest2,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(lists[req.URL.Path]))
	}))
	defer server.Close()

	b := newBook(t, "# my lists", server.URL+"/1", "", server.URL+"/2")
	if got := b.Resolve("both.i2p:80"); got != "both.i2p:80" {
		t.Errorf("resolved to %s before the first download", got)
	}
	if err := b.update(context.Background(), server.Client()); err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]string{
		"both.i2p:80":    addr1 + ":80", // the first list wins
		"Second.i2p":     addr2,
		"broken.i2p":     "broken.i2p",
		"example.com:80": "example.com:80",
		"abc.b32.i2p:80": "abc.b32.i2p:80",
	} {
		if got := b.Resolve(addr); got != want {
			t.Errorf("%s resolved to %s, want %s", addr, got, want)
		}
	}
	if got := len(b.names()); got != 2 {
		t.Errorf("got %d names, want 2", got)
	}
}

// TestUpdateNotModified verifies that a list is only downloaded again when it is
// due and has changed.
func TestUpdateNotModified(t *testing.T) {
	dest, addr := destination(t, 1)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests++
		if req.Header.Get("If-None-Match") == `"1"` && req.Header.Get("If-Modified-Since") == "yesterday" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"1"`)
		w.Header().Set("Last-Modified", "yesterday")
		_, _ = w.Write([]byte("one.i2p=" + dest))
	}))
	defer server.Close()

	b := newBook(t, server.URL)
	for want, due := range []bool{true, false, true} {
		if due && want > 0 {
			makeDue(t, b, server.URL)
		}
		if err := b.update(context.Background(), server.Client()); err != nil {
			t.Fatal(err)
		}
		if anyDue(b) || !b.Complete() {
			t.Error("list is due or missing right after an update")
		}
	}
	if requests != 2 {
		t.Errorf("got %d requests, want 2", requests)
	}
	if got := b.Resolve("one.i2p"); got != addr {
		t.Errorf("resolved to %s", got)
	}
}

// TestUpdateKeepsListOnFailure verifies that bad answers don't replace a list,
// and that the list stays due.
func TestUpdateKeepsListOnFailure(t *testing.T) {
	dest, addr := destination(t, 1)
	var answer http.HandlerFunc
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { answer(w, req) }))
	defer server.Close()

	b := newBook(t, server.URL)
	answer = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("one.i2p=" + dest)) }
	if err := b.update(context.Background(), server.Client()); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]http.HandlerFunc{
		"error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"page":  func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>key=value</html>")) },
		"incomplete": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write([]byte("two.i2p=" + dest + "\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			answer = bad
			makeDue(t, b, server.URL)
			if err := b.update(context.Background(), server.Client()); err == nil {
				t.Error("got no error")
			}
			if !anyDue(b) {
				t.Error("list isn't due after a failure")
			}
			if one, two := b.Resolve("one.i2p"), b.Resolve("two.i2p"); one != addr || two != "two.i2p" {
				t.Errorf("resolved to %s and %s", one, two)
			}
		})
	}
}

// TestRun verifies that lists arrive over the given connection, that a server
// that doesn't answer doesn't delay the others, and that Run ends.
func TestRun(t *testing.T) {
	dest, addr := destination(t, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Host == "slow.i2p" {
			<-req.Context().Done()
			return
		}
		_, _ = w.Write([]byte("one.i2p=" + dest))
	}))
	defer server.Close()

	b := newBook(t, "http://slow.i2p/hosts.txt", "http://fast.i2p/hosts.txt")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx, func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		})
	}()
	for start := time.Now(); b.Resolve("one.i2p") != addr; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Error("the list didn't arrive")
			break
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("Run didn't end")
	}
}

func TestSubscriptions(t *testing.T) {
	b := New(t.TempDir())
	if got := b.subscriptions(); !slices.Equal(got, DefaultSubscriptions) || !anyDue(b) {
		t.Errorf("got %v without a file", got)
	}
	if b.Complete() {
		t.Error("complete before the first download")
	}
	if b = newBook(t); len(b.subscriptions()) != 0 || anyDue(b) || !b.Complete() {
		t.Error("an empty file should turn subscriptions off")
	}
	b = New("")
	b.Run(context.Background(), nil)
	if b.Dir() != "" || b.Resolve("one.i2p") != "one.i2p" {
		t.Error("an address book without a folder should have no names")
	}
}
