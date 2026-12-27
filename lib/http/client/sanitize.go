package httpclient

import (
	"net"
	"net/http"

	"github.com/elazarl/goproxy"
	httpinspector "github.com/go-i2p/go-connfilter/http"
)

// defaultHTTPClientRequestFilter removes headers that could leak identity
// or system information and normalizes User-Agent.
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
	}

	for _, header := range headersToRemove {
		req.Header.Del(header)
	}

	// Normalize User-Agent to prevent fingerprinting
	if ua := req.Header.Get("User-Agent"); ua == "" {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; rv:102.0) Gecko/20100101 Firefox/102.0")
	}

	return nil
}

// DefaultHTTPClientConfig returns an httpinspector.Config pre-configured with
// privacy-protecting defaults for HTTP client tunnels. It strips identifying
// headers and normalizes User-Agent to prevent fingerprinting.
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
