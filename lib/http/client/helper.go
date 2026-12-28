package httpclient

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/elazarl/goproxy"
	"github.com/go-i2p/i2pkeys"
)

// AddressHelpers remembers the addresses in address helper links, such as
// http://forum.i2p/?i2paddresshelper=destination. Jump services and other sites
// use these links for sites that are not in every address book. The addresses
// are only used for names that the router doesn't know, so a link can't
// redirect a known name.
//
// The zero value is ready to use, and all methods are safe for concurrent use.
type AddressHelpers struct {
	mu    sync.RWMutex
	hosts map[string]string
}

// FilterProxy takes the address helper out of the requests to proxy, as it is
// not meant for the site. Browsers are redirected to the address without it.
func (a *AddressHelpers) FilterProxy(proxy *goproxy.ProxyHttpServer) {
	proxy.OnRequest().DoFunc(func(req *http.Request, _ *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		if !NeedsJump(req.URL.Host) {
			return req, nil
		}
		helper, query := cutAddressHelper(req.URL.RawQuery)
		if helper == "" {
			return req, nil
		}
		dest, err := addressHelperHost(helper)
		if err != nil {
			return req, goproxy.NewResponse(req, goproxy.ContentTypeText, http.StatusBadRequest, "The link has an invalid address: "+err.Error())
		}
		a.add(req.URL.Hostname(), dest)

		req.URL.RawQuery = query
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			return req, nil
		}
		resp := goproxy.NewResponse(req, goproxy.ContentTypeText, http.StatusFound, "")
		resp.Header.Set("Location", req.URL.String())
		resp.Header.Set("Cache-Control", "no-store")
		return req, resp
	})
}

// add remembers the first address of a name.
func (a *AddressHelpers) add(host, dest string) {
	host = strings.ToLower(host)
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.hosts[host]; ok {
		return
	}
	if a.hosts == nil || len(a.hosts) >= maxCacheEntries {
		a.hosts = make(map[string]string)
	}
	a.hosts[host] = dest
}

// Resolve replaces the name in addr with its remembered address, or returns
// addr if there is none.
func (a *AddressHelpers) Resolve(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = addr, ""
	}
	a.mu.RLock()
	dest, ok := a.hosts[strings.ToLower(host)]
	a.mu.RUnlock()
	if !ok {
		return addr
	}
	if port != "" {
		return net.JoinHostPort(dest, port)
	}
	return dest
}

// cutAddressHelper returns the address helper of a query and the query without it.
func cutAddressHelper(query string) (helper, rest string) {
	var kept []string
	for _, param := range strings.Split(query, "&") {
		if value, ok := strings.CutPrefix(param, "i2paddresshelper="); ok {
			helper, _ = url.PathUnescape(value)
		} else {
			kept = append(kept, param)
		}
	}
	return helper, strings.Join(kept, "&")
}

// addressHelperHost returns the b32 address for an address helper, which is a
// b32 address or a base64 destination.
func addressHelperHost(helper string) (string, error) {
	if lower := strings.ToLower(helper); strings.HasSuffix(lower, ".b32.i2p") {
		return lower, nil
	}
	addr, err := i2pkeys.NewI2PAddrFromString(helper)
	if err != nil {
		return "", err
	}
	return addr.Base32(), nil
}
