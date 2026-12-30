package httpclient

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/elazarl/goproxy"
	httpinspector "github.com/go-i2p/go-connfilter/http"
)

// The User-Agent for all requests, the same as Java I2P sends, so that users
// can't be told apart by it.
const (
	userAgentI2P      = "MYOB/6.66 (AN/ON)"
	userAgentClearnet = "Mozilla/5.0 (Windows NT 10.0; rv:128.0) Gecko/20100101 Firefox/128.0"
)

// defaultHTTPClientRequestFilter removes headers that could leak identity
// or system information and replaces the User-Agent.
func defaultHTTPClientRequestFilter(req *http.Request) error {
	headersToRemove := []string{
		"X-Forwarded-For",
		"X-Real-IP",
		"Via",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"Forwarded",
		"Client-IP",
		"True-Client-IP",
		"X-Client-IP",
		"X-Host",
		"X-ProxyUser-Ip",
		"From",
	}

	for _, header := range headersToRemove {
		req.Header.Del(header)
	}

	// Accept-Language and the like tell the language and the browser.
	for header := range req.Header {
		if strings.HasPrefix(header, "Accept-") && header != "Accept-Encoding" {
			req.Header.Del(header)
		}
	}

	// Other sites must not learn where the user comes from. I2P sites get only
	// the path, as from Java I2P: some refuse requests with a complete Referer.
	if referer, err := url.Parse(req.Referer()); err != nil || !strings.EqualFold(referer.Host, req.Host) {
		req.Header.Del("Referer")
	} else if req.Referer() != "" && IsI2PAddress(req.Host) {
		req.Header.Set("Referer", referer.RequestURI())
	}

	// NTLM sends the name of the user and of the computer.
	if auth := strings.ToLower(req.Header.Get("Authorization")); strings.HasPrefix(auth, "ntlm") || strings.HasPrefix(auth, "negotiate") {
		req.Header.Del("Authorization")
	}

	if IsI2PAddress(req.Host) {
		req.Header.Set("User-Agent", userAgentI2P)
	} else {
		req.Header.Set("User-Agent", userAgentClearnet)
	}

	return nil
}

// DefaultHTTPClientConfig returns an httpinspector.Config pre-configured with
// privacy-protecting defaults for HTTP client tunnels. It strips identifying
// headers and replaces the User-Agent to prevent fingerprinting.
func DefaultHTTPClientConfig() httpinspector.Config {
	return httpinspector.Config{
		OnRequest: defaultHTTPClientRequestFilter,
		OnResponse: func(resp *http.Response) error {
			return nil
		},
	}
}

// ApplyHTTPClientFilters wraps a listener with HTTP client-side filtering.
// Removes potentially identifying headers from requests.
func ApplyHTTPClientFilters(listener net.Listener) net.Listener {
	return httpinspector.New(listener, DefaultHTTPClientConfig())
}

// FilterProxy applies the callbacks of config to every request and response of
// proxy. An inspector around the listener does not work for a proxy: it rewrites
// requests to the form for web servers and only sees the first one of a connection.
func FilterProxy(proxy *goproxy.ProxyHttpServer, config httpinspector.Config) {
	proxy.OnRequest().DoFunc(func(req *http.Request, _ *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		if config.OnRequest != nil {
			if err := config.OnRequest(req); err != nil {
				return req, goproxy.NewResponse(req, goproxy.ContentTypeText, http.StatusForbidden, err.Error())
			}
		}
		return req, nil
	})
	proxy.OnResponse().DoFunc(func(resp *http.Response, ctx *goproxy.ProxyCtx) *http.Response {
		if resp != nil && config.OnResponse != nil {
			if err := config.OnResponse(resp); err != nil {
				_ = resp.Body.Close()
				return goproxy.NewResponse(ctx.Req, goproxy.ContentTypeText, http.StatusBadGateway, err.Error())
			}
		}
		return resp
	})
}
