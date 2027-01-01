package main

import (
	"io"
	"net/http"
	"sync/atomic"
)

const startingPage = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="refresh" content="1">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>I2P router is starting</title>
<style>body{font-family:sans-serif;max-width:40em;margin:4em auto;padding:0 1em}</style>
</head>
<body>
<h1>The I2P router is starting</h1>
<p>This can take up to a minute the first time. The console opens here when the router is ready.</p>
</body>
</html>
`

// startingHandler answers with a page that reloads itself until the console is
// ready. Loading the tunnels takes until the router is connected.
type startingHandler struct {
	console atomic.Pointer[http.Handler]
}

func (h *startingHandler) Ready(console http.Handler) { h.console.Store(&console) }

func (h *startingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if console := h.console.Load(); console != nil {
		(*console).ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, startingPage)
}
