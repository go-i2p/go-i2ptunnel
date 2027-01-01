package addressbook

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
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
		if anyDue(b) {
			t.Error("list is due right after an update")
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

// TestUpdateCutOff verifies that a list that breaks off doesn't replace a better
// one, however the server marks its end.
// Why: half of the names were gone until the list changed on the server, as the
// half was kept with the ETag of the whole list.
func TestUpdateCutOff(t *testing.T) {
	var list strings.Builder
	for i := range 40 {
		dest, _ := destination(t, byte(i))
		fmt.Fprintf(&list, "site%02d.i2p=%s\n", i, dest)
	}
	whole := list.String()
	line := len(whole) / 40
	for _, end := range []struct{ name, header string }{
		{"no length", "Connection: close"},
		{"length", fmt.Sprintf("Content-Length: %d", len(whole))},
		{"chunks", "Transfer-Encoding: chunked"},
	} {
		for _, test := range []struct {
			name       string
			cut, names int
		}{
			{"in a name", 20*line + 3, 20},
			{"in an address", 21*line - 9, 20}, // the rest is a valid address too
			{"after a line", 20 * line, 20},
		} {
			t.Run(end.name+"/"+test.name, func(t *testing.T) {
				cut, asked := 0, ""
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					asked = req.Header.Get("If-None-Match")
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					body, rest := whole[:cut], ""
					if end.name == "chunks" {
						body, rest = fmt.Sprintf("%x\r\n%s", len(whole), body), "\r\n0\r\n\r\n"
					}
					if cut < len(whole) {
						rest = ""
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nETag: \"1\"\r\n"+end.header+"\r\n\r\n"+body+rest)
				}))
				defer server.Close()
				b := newBook(t, server.URL)
				update := func(size, names int, ok, due bool) {
					t.Helper()
					cut = size
					if err := b.update(context.Background(), server.Client()); (err == nil) != ok {
						t.Errorf("got error %v", err)
					}
					if got := len(b.names()); got != names || anyDue(b) != due {
						t.Errorf("got %d names, due %v, want %d, due %v", got, anyDue(b), names, due)
					}
				}
				// Without a length, a cut after a line only shows by the names that are missing.
				hidden := end.name == "no length" && test.name == "after a line"
				if !hidden {
					update(test.cut, test.names, false, true) // better than nothing
				}
				update(len(whole), 40, true, false)
				if asked != "" {
					t.Error("asked if the list has changed since the half one")
				}
				makeDue(t, b, server.URL)
				update(test.cut, 40, false, true)
				update(len(whole), 40, true, false)
			})
		}
	}
}

// TestUpdateDoubted verifies that a list that looks incomplete is taken once it
// comes twice in a row, as it may really be that way.
func TestUpdateDoubted(t *testing.T) {
	dest, _ := destination(t, 1)
	names := func(n int) string {
		var list strings.Builder
		for i := range n {
			fmt.Fprintf(&list, "site%d.i2p=%s\n", i, dest)
		}
		return list.String()
	}
	list := names(40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, list)
	}))
	defer server.Close()
	closing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.0 200 OK\r\n\r\n"+list)
	}))
	defer closing.Close()
	books := map[string]*Book{server.URL: newBook(t, server.URL), closing.URL: newBook(t, closing.URL)}

	for _, test := range []struct {
		name, url, list string
		names           int
		ok              bool
	}{
		{"whole list", server.URL, names(40), 40, true},
		{"a few names less", server.URL, names(36), 36, true},
		{"many names less", server.URL, names(18), 36, false},
		{"another half", server.URL, names(17), 36, false},
		{"the same again", server.URL, names(17), 17, true},
		{"more names", server.URL, names(40), 40, true},
		{"last line without an end", closing.URL, strings.TrimSpace(names(40)), 39, false},
		{"last line without an end again", closing.URL, strings.TrimSpace(names(40)), 40, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := books[test.url]
			if !b.due(test.url) {
				makeDue(t, b, test.url)
			}
			list = test.list
			if err := b.update(context.Background(), http.DefaultClient); (err == nil) != test.ok {
				t.Errorf("got error %v", err)
			}
			if got := len(b.names()); got != test.names || anyDue(b) == test.ok {
				t.Errorf("got %d names, due %v, want %d", got, anyDue(b), test.names)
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
	if b = newBook(t); len(b.subscriptions()) != 0 || anyDue(b) {
		t.Error("an empty file should turn subscriptions off")
	}
	b = New("")
	b.Run(context.Background(), nil)
	if b.Dir() != "" || b.Resolve("one.i2p") != "one.i2p" {
		t.Error("an address book without a folder should have no names")
	}
}
