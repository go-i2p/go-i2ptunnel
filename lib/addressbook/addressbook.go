// Package addressbook subscribes to lists of I2P names, as published by address
// book servers such as reg.i2p. The lists are meant for names that the router
// doesn't know, so they can't replace the user's own names or the built-in ones.
package addressbook

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-i2p/i2pkeys"
)

// DefaultDir is the folder of the address book in the current directory.
const DefaultDir = "addressbook"

// DefaultSubscriptions are the lists that an address book uses when it has no
// subscriptions.txt. The first list that has a name wins.
var DefaultSubscriptions = []string{
	// reg.i2p, by its b32 address as routers may not know the name.
	"http://shx5vqsw7usdaunyzr2qmes2fq37oumybpudrd4jjj4e4vk4uusa.b32.i2p/export/hosts.txt",
	"http://stats.i2p/cgi-bin/newhosts.txt",
	"http://notbob.i2p/hosts.txt",
}

// UpdateInterval is how often a list is downloaded, as in Java I2P.
const UpdateInterval = 12 * time.Hour

const (
	// subscriptionsFile lists the user's subscriptions, one URL per line.
	subscriptionsFile = "subscriptions.txt"
	// listsDir holds the downloaded lists.
	listsDir = "subscriptions"
	// maxListSize limits a downloaded list. The full lists have less than 1 MB.
	maxListSize = 8 << 20
	// The headers of the last download are kept in comments of the list.
	etagComment         = "#etag="
	lastModifiedComment = "#last-modified="

	// checkInterval is how often the lists are checked for being due.
	checkInterval = time.Minute
	// retryDelay is the first wait after a failed download, it doubles each time.
	retryDelay = 10 * time.Second
	// downloadTimeout limits the download of each list.
	downloadTimeout = 5 * time.Minute
)

var (
	errCutOff = errors.New("list seems to have been cut off")
	errShrunk = errors.New("list has lost many names")
)

// updating makes tunnels that share an address book download its lists once.
var updating sync.Mutex

// Book is an address book in a folder. All methods are safe for concurrent use,
// and a nil Book has no names.
type Book struct {
	dir string

	mu    sync.Mutex
	state string            // the files that were loaded, to notice changes
	hosts map[string]string // name -> b32 address
	// doubted has the checksums of downloads that didn't look complete, by URL.
	doubted map[string][sha256.Size]byte
}

// New returns the address book in dir, or nil if dir is empty.
func New(dir string) *Book {
	if dir == "" {
		return nil
	}
	return &Book{dir: dir}
}

// Dir returns the folder of the address book.
func (b *Book) Dir() string {
	if b == nil {
		return ""
	}
	return b.dir
}

// Resolve replaces the name in addr with its b32 address, or returns addr if no
// list has the name.
func (b *Book) Resolve(addr string) string {
	if b == nil {
		return addr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = addr, ""
	}
	dest, ok := b.names()[strings.ToLower(host)]
	if !ok {
		return addr
	}
	if port != "" {
		return net.JoinHostPort(dest, port)
	}
	return dest
}

// names returns the names of the lists. It reads them again if they have changed.
func (b *Book) names() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()

	urls := b.subscriptions()
	var state strings.Builder
	for _, url := range urls {
		if info, err := os.Stat(b.listFile(url)); err == nil {
			fmt.Fprintf(&state, "%s %d %d\n", url, info.Size(), info.ModTime().UnixNano())
		}
	}
	if state.String() == b.state {
		return b.hosts
	}

	b.state, b.hosts = state.String(), make(map[string]string)
	for _, url := range urls {
		data, err := os.ReadFile(b.listFile(url))
		if err != nil {
			continue
		}
		for name, dest := range parseHosts(data) {
			if _, ok := b.hosts[name]; !ok {
				b.hosts[name] = dest.Base32()
			}
		}
	}
	log.WithField("dir", b.dir).WithField("names", len(b.hosts)).Info("Address book loaded")
	return b.hosts
}

// Run keeps the lists up to date until ctx is done. The downloads use dial,
// which must connect over I2P.
func (b *Book) Run(ctx context.Context, dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	if b == nil {
		return
	}
	client := &http.Client{
		Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true},
		Timeout:   downloadTimeout,
	}
	retry := retryDelay
	for {
		wait := checkInterval
		if err := b.update(ctx, client); err != nil && ctx.Err() == nil {
			log.WithError(err).WithField("retry", retry).Warn("Failed to update the address book")
			wait = retry
			retry = min(2*retry, UpdateInterval)
		} else {
			retry = retryDelay
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// update downloads the lists that are due, all at once so that a server that
// can't be reached doesn't delay the other lists.
func (b *Book) update(ctx context.Context, client *http.Client) error {
	updating.Lock()
	defer updating.Unlock()

	urls := b.subscriptions()
	errs := make([]error, len(urls))
	var wg sync.WaitGroup
	for i, url := range urls {
		if !b.due(url) {
			continue
		}
		wg.Go(func() {
			if err := b.download(ctx, client, url); err != nil {
				errs[i] = fmt.Errorf("%s: %w", url, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// subscriptions returns the URLs of the lists. An empty subscriptions.txt turns
// them off.
func (b *Book) subscriptions() []string {
	data, err := os.ReadFile(filepath.Join(b.dir, subscriptionsFile))
	if os.IsNotExist(err) {
		return DefaultSubscriptions
	}
	var urls []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			urls = append(urls, line)
		}
	}
	return urls
}

// listFile returns where the list from url is kept.
func (b *Book) listFile(url string) string {
	name := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' {
			return c
		}
		return '_'
	}, strings.TrimPrefix(url, "http://"))
	return filepath.Join(b.dir, listsDir, name)
}

func (b *Book) due(url string) bool {
	info, err := os.Stat(b.listFile(url))
	return err != nil || time.Since(info.ModTime()).Abs() >= UpdateInterval
}

func (b *Book) download(ctx context.Context, client *http.Client, url string) error {
	path := b.listFile(url)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	// The same headers as other routers send.
	req.Header.Set("User-Agent", "Wget/1.11.4")
	req.Header.Set("Accept-Encoding", "identity")
	etag, lastModified := listHeaders(path)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		now := time.Now()
		return os.Chtimes(path, now, now)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListSize+1))
	if len(data) > maxListSize {
		return fmt.Errorf("list is larger than %d bytes", maxListSize)
	}
	names := len(parseHosts(data))
	if names == 0 {
		return errors.Join(err, errors.New("list has no valid names"))
	}
	old, _ := os.ReadFile(path)
	oldNames := len(parseHosts(old))
	if err == nil {
		err = b.doubt(url, resp, data, names, oldNames)
	}
	if err != nil {
		// Some names are better than none, but the list stays due.
		data = data[:bytes.LastIndexByte(data, '\n')+1]
		if len(parseHosts(data)) > oldNames {
			noHeaders := etagComment + "\n" + lastModifiedComment + "\n"
			err = errors.Join(err, replaceFile(path, append([]byte(noHeaders), data...)))
			err = errors.Join(err, os.Chtimes(path, time.Unix(0, 0), time.Unix(0, 0)))
		}
		return err
	}

	header := etagComment + resp.Header.Get("ETag") + "\n" +
		lastModifiedComment + resp.Header.Get("Last-Modified") + "\n"
	if err := replaceFile(path, append([]byte(header), data...)); err != nil {
		return err
	}
	log.WithField("url", url).WithField("names", names).Info("Address book list updated")
	return nil
}

// doubt returns an error if a downloaded list doesn't look complete: over I2P, a
// connection that breaks looks like one that was closed, so without a length only
// the last line shows it. A list that comes twice in a row is taken as it is.
func (b *Book) doubt(url string, resp *http.Response, data []byte, names, oldNames int) error {
	var err error
	if resp.ContentLength < 0 && len(resp.TransferEncoding) == 0 && !bytes.HasSuffix(data, []byte("\n")) {
		err = errCutOff
	} else if names < oldNames*9/10 {
		err = errShrunk
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	sum := sha256.Sum256(data)
	if err == nil || b.doubted[url] == sum {
		delete(b.doubted, url)
		return nil
	}
	if b.doubted == nil {
		b.doubted = make(map[string][sha256.Size]byte)
	}
	b.doubted[url] = sum
	return err
}

// listHeaders returns the ETag and Last-Modified headers of a downloaded list.
func listHeaders(path string) (etag, lastModified string) {
	file, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	if scanner.Scan() {
		etag, _ = strings.CutPrefix(scanner.Text(), etagComment)
	}
	if scanner.Scan() {
		lastModified, _ = strings.CutPrefix(scanner.Text(), lastModifiedComment)
	}
	return etag, lastModified
}

// parseHosts returns the valid entries of a list, which has a line
// name.i2p=destination for each name. Properties can follow after "#!".
func parseHosts(data []byte) map[string]i2pkeys.I2PAddr {
	hosts := make(map[string]i2pkeys.I2PAddr)
	for line := range strings.Lines(string(data)) {
		name, dest, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || !validName(name) {
			continue
		}
		dest, _, _ = strings.Cut(dest, "#!")
		if addr, err := i2pkeys.NewI2PAddrFromString(dest); err == nil {
			hosts[name] = addr
		}
	}
	return hosts
}

// validName reports whether a list may contain name.
func validName(name string) bool {
	if !strings.HasSuffix(name, ".i2p") || strings.HasSuffix(name, ".b32.i2p") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}

// replaceFile writes a file without readers ever seeing a part of it.
func replaceFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, err = temp.Write(data)
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}
