package httpclient

import (
	"bufio"
	"context"
	"net"
	"net/http"
)

// flushHandler sends every part of a response to the browser as it arrives.
// goproxy only does so for event streams.
func flushHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cut := false
		next.ServeHTTP(&flushWriter{ResponseWriter: w}, r.WithContext(context.WithValue(r.Context(), cutKey{}, &cut)))
		if cut {
			// With the header but no end, the browser doesn't take what it
			// has for the whole file, and doesn't ask again at once.
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	})
}

type flushWriter struct {
	http.ResponseWriter
}

func (w *flushWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	return n, http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack lets goproxy take over the connection for CONNECT and WebSocket.
func (w *flushWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Unwrap is for http.ResponseController.
func (w *flushWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
