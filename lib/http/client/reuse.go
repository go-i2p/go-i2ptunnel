package httpclient

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elazarl/goproxy"
)

const (
	// The same as Java I2P sends.
	acceptI2PGzip = "x-i2p-gzip;q=1.0, identity;q=0.5, deflate;q=0, gzip;q=0, *;q=0"

	// Java I2P closes connections that were idle for 2 minutes.
	idleTimeout      = 90 * time.Second
	idleConnsPerSite = 16

	maxResponseHeader = 1 << 20
)

// reuseConnections makes proxy use connections to I2P sites for more than one
// request. Java I2P server tunnels keep a connection open only for clients that
// accept their own encoding, x-i2p-gzip.
func reuseConnections(proxy *goproxy.ProxyHttpServer) {
	proxy.Tr.MaxIdleConnsPerHost = idleConnsPerSite
	proxy.Tr.IdleConnTimeout = idleTimeout
	dial := proxy.Tr.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	dial = new(openSites).watch(dial)
	proxy.Tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &siteConn{Conn: conn, reader: bufio.NewReader(conn)}, nil
	}
}

// acceptsI2PGzip returns req with the headers and the trace that make a siteConn
// decode the response.
func acceptsI2PGzip(req *http.Request) *http.Request {
	req.Header.Set("X-Accept-Encoding", acceptI2PGzip)
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if conn, ok := info.Conn.(*siteConn); ok {
				conn.newResponse.Store(true)
			}
		},
	}))
}

// siteConn removes the x-i2p-gzip encoding from responses. It covers the chunks
// too and nothing else tells where it ends, so http.Transport can't read it.
type siteConn struct {
	net.Conn
	reader      *bufio.Reader
	newResponse atomic.Bool // the next data is the header of a response
	response    io.Reader   // what is left of the header and of an encoded body
	done        bool        // the site sends nothing after the response
}

func (c *siteConn) Read(p []byte) (int, error) {
	for {
		if c.response != nil {
			n, err := c.response.Read(p)
			if !errors.Is(err, io.EOF) {
				return n, err
			}
			c.response = nil
			if n > 0 {
				return n, nil
			}
		}
		if c.done {
			return 0, io.EOF
		}
		if _, err := c.reader.Peek(1); err != nil {
			return 0, err
		}
		if !c.newResponse.CompareAndSwap(true, false) {
			return c.reader.Read(p)
		}
		if err := c.readHeader(); err != nil {
			return 0, err
		}
	}
}

// readHeader reads the header of a response, without the x-i2p-gzip encoding,
// and prepares reading the body if it has that encoding.
func (c *siteConn) readHeader() error {
	var header bytes.Buffer
	encoded, sized, continued := false, false, false
	for {
		line, err := c.reader.ReadSlice('\n')
		partial := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !partial {
			return err
		}
		if header.Len()+len(line) > maxResponseHeader {
			return errors.New("response header is too large")
		}
		if continued {
			header.Write(line)
			continued = partial
			continue
		}
		continued = partial
		name, value, _ := strings.Cut(string(line), ":")
		switch strings.ToLower(name) {
		case "content-encoding":
			if strings.EqualFold(strings.TrimSpace(value), "x-i2p-gzip") {
				encoded = true
				continue
			}
		case "content-length", "transfer-encoding":
			sized = true
		}
		header.Write(line)
		if len(bytes.TrimRight(line, "\r\n")) == 0 {
			break
		}
	}
	if bytes.HasPrefix(header.Bytes(), []byte("HTTP/1.1 1")) && !bytes.HasPrefix(header.Bytes(), []byte("HTTP/1.1 101")) {
		c.newResponse.Store(true)
	}
	if !encoded {
		c.response = &header
		return nil
	}
	c.response = io.MultiReader(&header, &gzipStream{reader: c.reader})
	c.done = !sized
	return nil
}

// gzipStream decompresses one gzip stream and reads nothing after it.
type gzipStream struct {
	reader *bufio.Reader
	gzip   *gzip.Reader
}

func (s *gzipStream) Read(p []byte) (int, error) {
	if s.gzip == nil {
		reader, err := gzip.NewReader(s.reader)
		if err != nil {
			return 0, err
		}
		reader.Multistream(false)
		s.gzip = reader
	}
	return s.gzip.Read(p)
}
