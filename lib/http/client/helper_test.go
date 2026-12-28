package httpclient

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/elazarl/goproxy"
)

const helperB32 = "udhdrtrcetjm5sxzskjyr5ztpeszydbh4dpl3pl4utgqqw2v4jna.b32.i2p"

// TestAddressHelpers verifies that the address in a link is remembered for its
// name and is not sent to the site.
func TestAddressHelpers(t *testing.T) {
	var gotQuery, gotBody string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotQuery, gotBody = req.URL.RawQuery, req.PostFormValue("a")
	}))
	defer site.Close()

	var helpers AddressHelpers
	proxy := goproxy.NewProxyHttpServer()
	proxy.Tr.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(site.URL) }
	helpers.FilterProxy(proxy)
	server := httptest.NewServer(proxy)
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)
	client := &http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	resp, err := client.Get("http://New.i2p/page?a=1&i2paddresshelper=" + helperB32 + "&b=%20")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if want := "http://New.i2p/page?a=1&b=%20"; resp.StatusCode != http.StatusFound || !strings.EqualFold(resp.Header.Get("Location"), want) {
		t.Errorf("got status %d to %q, want a redirect to %q", resp.StatusCode, resp.Header.Get("Location"), want)
	}
	if got := helpers.Resolve("new.i2p:80"); got != helperB32+":80" {
		t.Errorf("new.i2p resolves to %q", got)
	}

	resp, err = client.PostForm("http://post.i2p/?i2paddresshelper="+helperB32, url.Values{"a": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotQuery != "" || gotBody != "1" {
		t.Errorf("got status %d, query %q and form %q, want the form without the address", resp.StatusCode, gotQuery, gotBody)
	}

	resp, err = client.Get("http://bad.i2p/?i2paddresshelper=abc")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("got status %d for an invalid address, want 400", resp.StatusCode)
	}
	if got := helpers.Resolve("bad.i2p:80"); got != "bad.i2p:80" {
		t.Errorf("bad.i2p resolves to %q", got)
	}
}

// TestAddressHelpers_FirstWins verifies that a later link can't change the
// address of a name.
func TestAddressHelpers_FirstWins(t *testing.T) {
	var helpers AddressHelpers
	helpers.add("name.i2p", "first.b32.i2p")
	helpers.add("name.i2p", "second.b32.i2p")
	if got := helpers.Resolve("name.i2p"); got != "first.b32.i2p" {
		t.Errorf("name.i2p resolves to %q", got)
	}
}
