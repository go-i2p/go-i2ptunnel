package httpclient

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
)

// compress/gzip hands out text only in blocks of this size, or at the end.
const gzipWindow = 32 << 10

// gzipStream decompresses one gzip stream and reads nothing after it. It hands
// out the first block of the text as it arrives, so that a page appears early:
// until the block is complete, all that is there is decompressed again each time.
type gzipStream struct {
	reader *bufio.Reader
	gzip   *gzip.Reader // set after the first block

	try    gzip.Reader
	tried  int    // the compressed bytes that try has seen
	early  int    // the bytes of text that try has found
	unread []byte // the part of them that Read has not returned yet
}

func (s *gzipStream) Read(p []byte) (int, error) {
	for s.gzip == nil {
		if len(s.unread) > 0 {
			n := copy(p, s.unread)
			s.unread = s.unread[n:]
			return n, nil
		}
		if s.tryMore() {
			continue
		}
		reader, err := gzip.NewReader(s.reader)
		if err != nil {
			return 0, err
		}
		reader.Multistream(false)
		if _, err := io.CopyN(io.Discard, reader, int64(s.early)); err != nil {
			return 0, err
		}
		s.gzip = reader
	}
	return s.gzip.Read(p)
}

// tryMore waits for more data and decompresses the first block as far as it is
// there. It returns false if the block is complete or can't be completed.
func (s *gzipStream) tryMore() bool {
	if _, err := s.reader.Peek(s.tried + 1); err != nil {
		return false
	}
	s.tried = s.reader.Buffered()
	data, _ := s.reader.Peek(s.tried)
	if err := s.try.Reset(bytes.NewReader(data)); err != nil {
		return errors.Is(err, io.ErrUnexpectedEOF)
	}
	s.try.Multistream(false)
	text, err := io.ReadAll(io.LimitReader(&s.try, gzipWindow))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}
	s.unread = text[s.early:]
	s.early = len(text)
	return true
}
