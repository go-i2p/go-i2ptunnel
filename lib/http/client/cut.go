package httpclient

import (
	"compress/flate"
	"compress/gzip"
	"errors"
	"io"
	"net/http"

	"github.com/elazarl/goproxy"
)

type cutKey struct{}

// noticeCut makes flushHandler break off the response to the browser if the one
// from the site breaks off. goproxy ends it as if it were complete.
func noticeCut(next goproxy.RoundTripperFunc) goproxy.RoundTripperFunc {
	return func(req *http.Request, ctx *goproxy.ProxyCtx) (*http.Response, error) {
		resp, err := next(req, ctx)
		cut, ok := req.Context().Value(cutKey{}).(*bool)
		if err == nil && ok && resp.StatusCode != http.StatusSwitchingProtocols {
			endKnown := resp.ContentLength >= 0 || len(resp.TransferEncoding) > 0 || resp.Uncompressed
			resp.Body = &cutBody{ReadCloser: resp.Body, endKnown: endKnown, cut: cut}
		}
		return resp, err
	}
}

type cutBody struct {
	io.ReadCloser
	endKnown bool // without it, closing the connection is the end
	cut      *bool
}

func (b *cutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.ErrUnexpectedEOF) || b.endKnown && err != nil && !errors.Is(err, io.EOF) && !isBadGzip(err) {
		*b.cut = true
	}
	return n, err
}

// isBadGzip reports whether the data is wrong, not incomplete.
func isBadGzip(err error) bool {
	var corrupt flate.CorruptInputError
	return errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.As(err, &corrupt)
}
