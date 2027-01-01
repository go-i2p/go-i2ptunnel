package httpclient

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"

	"github.com/elazarl/goproxy"
)

// DecompressResponses makes proxy ask for compressed responses and decompress
// them, in place of its transport. The transport holds back the end of a
// response until the site closes the connection, which some I2P sites don't do.
func DecompressResponses(proxy *goproxy.ProxyHttpServer) {
	proxy.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		ctx.RoundTripper = goproxy.RoundTripperFunc(roundTripCompressed)
		return req, nil
	})
}

func roundTripCompressed(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Response, error) {
	// A part of a compressed page can't be decompressed.
	if req.Method == http.MethodHead || req.Header.Get("Range") != "" {
		req.Header.Set("Accept-Encoding", "identity")
		return roundTrip(req, ctx)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := roundTrip(req, ctx)
	if err != nil || !strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		return resp, err
	}
	resp.Body = &gzipBody{
		ReadCloser: resp.Body,
		// The connection can be used again if the end of the body is known and read.
		drain: resp.ContentLength >= 0 || len(resp.TransferEncoding) > 0,
	}
	resp.ContentLength = -1
	resp.Uncompressed = true
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	return resp, nil
}

// roundTrip sends a request. With a connect delay a site that can't be reached
// shows only now, as a connection that ends without a response.
func roundTrip(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Response, error) {
	resp, err := ctx.Proxy.Tr.RoundTrip(req)
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
		err = fmt.Errorf("%s did not answer: %w", req.URL.Hostname(), err)
	}
	return resp, err
}

// gzipBody decompresses a body and ends with the compressed data.
type gzipBody struct {
	io.ReadCloser
	reader *gzip.Reader
	drain  bool
}

func (b *gzipBody) Read(p []byte) (int, error) {
	if b.reader == nil {
		reader, err := gzip.NewReader(b.ReadCloser)
		if err != nil {
			return 0, err
		}
		reader.Multistream(false)
		b.reader = reader
	}
	n, err := b.reader.Read(p)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	if n > 0 {
		return n, nil
	}
	if b.drain {
		_, _ = io.Copy(io.Discard, b.ReadCloser)
	}
	return 0, io.EOF
}
