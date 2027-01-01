package httpclient

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/elazarl/goproxy"
)

// DecompressResponses makes proxy ask for compressed responses and decompress
// them, in place of its transport. The transport holds back the end of a
// response until the site closes the connection, which some I2P sites don't do.
// It also keeps connections to sites open for more requests. The DialContext of
// the transport must be set before.
func DecompressResponses(proxy *goproxy.ProxyHttpServer) {
	reuseConnections(proxy)
	proxy.OnRequest().DoFunc(func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Request, *http.Response) {
		ctx.RoundTripper = goproxy.RoundTripperFunc(roundTripCompressed)
		return req, nil
	})
}

func roundTripCompressed(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Response, error) {
	if IsI2PAddress(req.URL.Host) {
		req = acceptsI2PGzip(req)
	}
	// A part of a compressed page can't be decompressed.
	if req.Method == http.MethodHead || req.Header.Get("Range") != "" {
		req.Header.Set("Accept-Encoding", "identity")
		return ctx.Proxy.Tr.RoundTrip(req)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := ctx.Proxy.Tr.RoundTrip(req)
	if err == nil && len(resp.TransferEncoding) > 0 {
		resp.Body = &chunkedBody{ReadCloser: resp.Body, start: gzipWindow}
	}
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

// gzipBody decompresses a body and ends with the compressed data.
type gzipBody struct {
	io.ReadCloser
	reader *gzipStream
	drain  bool
}

func (b *gzipBody) Read(p []byte) (int, error) {
	if b.reader == nil {
		b.reader = &gzipStream{reader: bufio.NewReaderSize(b.ReadCloser, gzipWindow)}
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

// chunkedBody returns the start of a chunked body as it arrives. Reading much of
// it at once waits until all of that is there.
type chunkedBody struct {
	io.ReadCloser
	start int
}

func (b *chunkedBody) Read(p []byte) (int, error) {
	if b.start > 0 && len(p) > 512 {
		p = p[:512]
	}
	n, err := b.ReadCloser.Read(p)
	b.start -= n
	return n, err
}
