package httpclient

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/elazarl/goproxy"
)

// TestDecompressResponses_PartsAsTheyArrive verifies that the browser gets the
// first text of a page while the site still sends the rest.
func TestDecompressResponses_PartsAsTheyArrive(t *testing.T) {
	var numbers strings.Builder
	for i := range 20000 {
		numbers.WriteString(strconv.Itoa(i) + " ")
	}
	page := numbers.String()
	data := compress(t, page)
	part := len(data) / 20 // far less than 32 KB of text
	chunk, end := fmt.Sprintf("%x\r\n", len(data)), "\r\n0\r\n\r\n"
	inside := compress(t, fmt.Sprintf("%x\r\n", len(page))+page+end)
	for _, test := range []struct{ name, header, start, end string }{
		{"length", "Content-Encoding: gzip\r\nContent-Length: " + strconv.Itoa(len(data)) + "\r\n", "", ""},
		{"chunked", "Content-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n", chunk, end},
		{"until closed", "Content-Encoding: gzip\r\nConnection: close\r\n", "", ""},
		{"no compression", "Transfer-Encoding: chunked\r\n", fmt.Sprintf("%x\r\n", len(page)), end},
		{"x-i2p-gzip", "Content-Encoding: x-i2p-gzip\r\nContent-Length: " + strconv.Itoa(len(page)) + "\r\n", "", ""},
		{"x-i2p-gzip around chunks", "Content-Encoding: x-i2p-gzip\r\nTransfer-Encoding: chunked\r\n", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data := data
			switch test.name {
			case "no compression":
				data = []byte(page)
			case "x-i2p-gzip around chunks":
				data = inside
			}
			received := make(chan struct{})
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, buf, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = buf.WriteString("HTTP/1.1 200 OK\r\n" + test.header + "\r\n" + test.start)
				_, _ = buf.Write(data[:part])
				_ = buf.Flush()
				select {
				case <-received:
				case <-time.After(5 * time.Second):
					return
				}
				_, _ = buf.Write(data[part:])
				_, _ = buf.WriteString(test.end)
				_ = buf.Flush()
			}))
			defer site.Close()

			proxy := goproxy.NewProxyHttpServer()
			proxy.Tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
				return net.Dial("tcp", site.Listener.Addr().String())
			}
			DecompressResponses(proxy)
			server := httptest.NewServer(flushHandler(proxy))
			defer server.Close()
			proxyURL, _ := url.Parse(server.URL)
			client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableCompression: true}}
			resp, err := client.Get("http://site.i2p/")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body := make([]byte, 1000)
			if _, err := io.ReadFull(resp.Body, body); err != nil {
				t.Fatalf("nothing arrived before the rest was sent: %v", err)
			}
			close(received)
			rest, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if string(body)+string(rest) != page {
				t.Errorf("got %d bytes, want the %d bytes of the page", len(body)+len(rest), len(page))
			}
		})
	}
}

// TestGzipStream compares the text with what compress/gzip returns, for whole,
// broken off and damaged data that arrives in parts of any size.
func TestGzipStream(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		text := make([]byte, random.IntN(100000))
		letters := 1 + random.IntN(256)
		for i := range text {
			text[i] = byte(random.IntN(letters))
		}
		var data bytes.Buffer
		w, _ := gzip.NewWriterLevel(&data, random.IntN(10))
		for rest := text; len(rest) > 0; {
			n := 1 + random.IntN(len(rest))
			_, _ = w.Write(rest[:n])
			if random.IntN(2) == 0 {
				_ = w.Flush()
			}
			rest = rest[n:]
		}
		_ = w.Close()
		sent := data.Bytes()
		switch random.IntN(3) {
		case 0:
			sent = sent[:random.IntN(len(sent))]
		case 1:
			sent[random.IntN(len(sent))]++
		}

		var want []byte
		reader, wantErr := gzip.NewReader(bytes.NewReader(sent))
		if wantErr == nil {
			reader.Multistream(false)
			want, wantErr = io.ReadAll(reader)
		}
		after := "the next response"
		source := io.MultiReader(bytes.NewReader(sent), strings.NewReader(after))
		if wantErr != nil {
			source = bytes.NewReader(sent)
		}
		buffered := bufio.NewReaderSize(&partReader{source, random}, gzipWindow)
		got, err := io.ReadAll(iotest.OneByteReader(&gzipStream{reader: buffered}))
		if !bytes.Equal(got, want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
			t.Fatalf("got %d bytes and error %v, want %d bytes and %v", len(got), err, len(want), wantErr)
		}
		if err == nil {
			if rest, _ := io.ReadAll(buffered); string(rest) != after {
				t.Fatalf("got %q after the stream, want %q", rest, after)
			}
		}
	}
}

// partReader returns parts of random size.
type partReader struct {
	io.Reader
	random *rand.Rand
}

func (r *partReader) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:1+r.random.IntN(min(len(p), 3000))])
}
