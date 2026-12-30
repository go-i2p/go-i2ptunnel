package httpclient

import (
	"errors"
	"html/template"
	"net"
	"net/http"
	"strings"

	"github.com/elazarl/goproxy"
)

var errorPage = template.Must(template.New("error").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>body{font-family:sans-serif;max-width:40em;margin:4em auto;padding:0 1em}pre{white-space:pre-wrap;overflow-wrap:anywhere}</style>
</head>
<body>
<h1>{{.Title}}</h1>
<p><b>{{.Host}}</b> {{.Text}}</p>
{{if .URL}}<p><a href="{{.URL}}">Try again</a></p>
{{end}}<details><summary>Details</summary><pre>{{.Error}}</pre></details>
</body>
</html>
`))

// ShowErrorPages makes proxy answer with a readable page if a site can't be
// loaded, but only where a browser shows it: not in place of images or scripts.
func ShowErrorPages(proxy *goproxy.ProxyHttpServer) {
	proxy.OnResponse().DoFunc(func(resp *http.Response, ctx *goproxy.ProxyCtx) *http.Response {
		if resp != nil || ctx.Error == nil || !strings.Contains(ctx.Req.Header.Get("Accept"), "text/html") {
			return resp
		}
		return errorResponse(ctx.Req, ctx.Error)
	})
}

func errorResponse(req *http.Request, err error) *http.Response {
	page := struct{ Title, Host, Text, URL, Error string }{
		Title: "The site did not answer",
		Host:  req.URL.Hostname(),
		Text:  "may be offline, or the connection to it was lost. That is common on I2P, and a second try often works.",
		Error: err.Error(),
	}
	switch {
	case isUnresolved(err) && !strings.Contains(err.Error(), ".b32.i2p"):
		page.Title = "Site not found"
		page.Text = "is not in the address book. Check the spelling. The address book is updated regularly, so a new site may work later."
	case isLocalHost(req.URL.Host):
		page.Title = "Not an I2P site"
		page.Text = "is an address on this computer or its network. The proxy doesn't open those."
	case strings.Contains(err.Error(), "no outproxy configured"):
		page.Title = "Not an I2P site"
		page.Text = "is outside of I2P, and no outproxy is set up to reach it."
	case !IsI2PAddress(req.URL.Host):
		page.Text = "or the outproxy may be offline. A second try often works."
	}
	status := http.StatusBadGateway
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		status = http.StatusGatewayTimeout
	}
	if req.Method == http.MethodGet {
		page.URL = req.URL.String()
	}
	var body strings.Builder
	if err := errorPage.Execute(&body, page); err != nil {
		return nil
	}
	resp := goproxy.NewResponse(req, "text/html; charset=utf-8", status, body.String())
	resp.Header.Set("Cache-Control", "no-store")
	return resp
}
