package httpclient

/**
Jump Service Client
-------------------

Resolves human-readable .i2p hostnames to full I2P destinations via HTTP
jump services. In I2P, hostnames like "forum.i2p" are not DNS-resolvable;
they require an address book or jump service to translate them into base32
or base64 destinations that the SAM bridge can connect to. The router looks in
its address book first, the jump service is asked for names it doesn't know.

```
[Browser] -> http://forum.i2p/page
                    |
              [Dial via SAM]
                    |
         Does the router know it? ── Yes ──> Connected
                    |
                   No
                    |
         Query jump services: http://reg.i2p/jump/forum.i2p (by b32), then
         http://stats.i2p/cgi-bin/jump.cgi?a=forum.i2p
                    |
         Parse base64 destination from response
                    |
         Cache result with TTL
                    |
         Rewrite host to base32 and dial
```

This mirrors the Java I2P HTTP client tunnel's jump service behavior.
The jump service URLs are configurable, separated by commas. The next one is
asked if the ones before it don't know the name or don't answer in time.
**/

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-i2p/go-i2ptunnel/lib/addressbook"
	"github.com/go-i2p/i2pkeys"
	"golang.org/x/sync/singleflight"
)

// regHost is reg.i2p, by its b32 address as routers may not know the name.
const regHost = "shx5vqsw7usdaunyzr2qmes2fq37oumybpudrd4jjj4e4vk4uusa.b32.i2p"

// DefaultJumpServiceURL is the jump services that are asked, in this order.
const DefaultJumpServiceURL = "http://" + regHost + "/jump/,http://stats.i2p/cgi-bin/jump.cgi"

// defaultCacheTTL is how long resolved addresses stay cached before
// requiring a fresh lookup. 1 hour balances freshness with performance.
const defaultCacheTTL = 1 * time.Hour

// nextJumpServiceDelay is how long a jump service may take before the next one
// is asked too.
const nextJumpServiceDelay = 5 * time.Second

// jumpAnswerTime is how long each jump service gets at least once another one had
// no address. A connection request that got lost goes out again after 3 and 9 s.
const jumpAnswerTime = 15 * time.Second

// jumpTimeout is how long a lookup may take in all. Right after a start,
// connections and address books can take most of a minute.
const jumpTimeout = 60 * time.Second

// jumpRetryDelay is the wait before a jump service is asked again.
const jumpRetryDelay = 2 * time.Second

// unknownTTL is how long a jump service isn't asked again for a name that it had
// no address for. stats.i2p blocks clients that repeat such requests.
const unknownTTL = 1 * time.Minute

// errNoDestination is returned if a jump service answered without an address.
var errNoDestination = errors.New("jump service has no address")

// maxCacheEntries prevents unbounded memory growth from cached lookups.
const maxCacheEntries = 1000

// jumpCacheEntry stores a resolved address with its expiration time.
type jumpCacheEntry struct {
	// destination is the resolved base64 or base32 I2P destination, or "" in
	// the entries of names that a jump service has no address for.
	destination string
	// expiresAt is when this cache entry should be considered stale.
	expiresAt time.Time
}

// JumpService resolves human-readable .i2p hostnames by querying a
// configurable jump service over HTTP. Results are cached with a TTL
// to avoid redundant network lookups.
//
// Thread-safe: all methods are safe for concurrent use.
type JumpService struct {
	// url is the jump service endpoints, separated by commas.
	url string
	// client performs HTTP requests to the jump service.
	// This is the I2P-routed HTTP client, NOT a clearnet client.
	client *http.Client
	// cacheTTL controls how long resolved addresses remain valid.
	cacheTTL time.Duration
	// mu protects the cache map from concurrent access.
	mu sync.RWMutex
	// cache maps hostnames to their resolved destinations.
	cache map[string]jumpCacheEntry
	// book is the address book that is asked before the jump services, or nil.
	book *addressbook.Book
	// lookups makes requests for the same name share one lookup.
	lookups singleflight.Group
}

// NewJumpService creates a jump service client with the given HTTP client
// and endpoint URL. The HTTP client should be configured to route through
// I2P (via the SAM bridge), since the jump service itself lives on I2P.
//
// A URL that ends with "/" or "=" is followed by the hostname, others get it
// in the parameter "a". Several URLs are separated by commas.
//
// If url is empty, DefaultJumpServiceURL is used.
// If client is nil, http.DefaultClient is used (typically wrong for I2P;
// the caller should provide an I2P-routed client).
func NewJumpService(client *http.Client, url string) *JumpService {
	if url == "" {
		url = DefaultJumpServiceURL
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &JumpService{
		url:      url,
		client:   client,
		cacheTTL: defaultCacheTTL,
		cache:    make(map[string]jumpCacheEntry),
	}
}

// SetClient replaces the HTTP client used for jump service lookups.
// Call this after the I2P Garlic session is initialized to provide a
// client that routes through I2P instead of the clearnet.
func (j *JumpService) SetClient(client *http.Client) {
	if client == nil {
		return
	}
	j.mu.Lock()
	j.client = client
	j.mu.Unlock()
}

// SetBook sets the address book that is asked before the jump services. While its
// lists are missing, lookups take their full time, as a list may bring the name.
func (j *JumpService) SetBook(book *addressbook.Book) {
	j.mu.Lock()
	j.book = book
	j.mu.Unlock()
}

// SetCacheTTL changes how long resolved addresses stay cached.
// Zero or negative values disable caching.
func (j *JumpService) SetCacheTTL(ttl time.Duration) {
	j.mu.Lock()
	j.cacheTTL = ttl
	j.mu.Unlock()
}

// NeedsJump reports whether the given hostname requires a jump service
// lookup. Base32 addresses (*.b32.i2p) are directly resolvable by SAM
// and don't need jump service resolution. Non-I2P addresses and empty
// strings also return false.
func NeedsJump(host string) bool {
	host = stripPort(host)
	if host == "" {
		return false
	}
	lower := strings.ToLower(host)
	// Must be an .i2p address
	if !strings.HasSuffix(lower, ".i2p") {
		return false
	}
	// Base32 addresses are directly resolvable — no jump needed
	if strings.HasSuffix(lower, ".b32.i2p") {
		return false
	}
	return true
}

// Lookup resolves a human-readable .i2p hostname to its destination.
// Returns the cached result if available and not expired.
// On cache miss, queries the configured jump service.
//
// Returns the base32 address and any error.
// The caller should use the returned destination to connect via SAM.
func (j *JumpService) Lookup(hostname string) (string, error) {
	hostname = stripPort(hostname)
	hostname = strings.ToLower(hostname)

	dest, err, _ := j.lookups.Do(hostname, func() (any, error) {
		// Check cache first (fast path)
		if dest, ok := j.getCached(hostname); ok {
			if dest == "" {
				return "", fmt.Errorf("%w for %s", errNoDestination, hostname)
			}
			return dest, nil
		}

		// Query jump services (slow path)
		dest, err := j.queryAll(hostname)
		if err != nil {
			return "", fmt.Errorf("jump service lookup failed for %s: %w", hostname, err)
		}

		// Cache the result
		j.putCache(hostname, dest)
		return dest, nil
	})
	return dest.(string), err
}

// queryAll asks the jump services in order and returns the first address. Once one
// has none, the others only get jumpAnswerTime. The name then counts as unknown
// for unknownTTL, unless one of them still answers with an address.
func (j *JumpService) queryAll(hostname string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), jumpTimeout)
	late := false
	defer func() {
		if !late {
			cancel()
		}
	}()
	j.mu.RLock()
	book := j.book
	j.mu.RUnlock()

	type answer struct {
		dest string
		err  error
	}
	services := strings.Split(j.url, ",")
	answers := make(chan answer, len(services))
	var errs []error
	var enough <-chan time.Time
	for asked := 0; len(errs) < len(services); {
		var next <-chan time.Time
		if asked < len(services) {
			service := strings.TrimSpace(services[asked])
			go func() {
				dest, err := j.queryOnce(ctx, service, hostname)
				answers <- answer{dest, err}
			}()
			asked++
		}
		if asked < len(services) {
			next = time.After(nextJumpServiceDelay)
		} else if enough == nil {
			enough = time.After(jumpAnswerTime)
		}
		select {
		case a := <-answers:
			if a.err == nil {
				return a.dest, nil
			}
			errs = append(errs, a.err)
		case <-next:
		case <-enough:
			if !errors.Is(errors.Join(errs...), errNoDestination) || !book.Complete() {
				enough = time.After(time.Second)
				continue
			}
			late = true
			j.putCache(hostname, "")
			go func() {
				defer cancel()
				for range len(services) - len(errs) {
					if a := <-answers; a.err == nil {
						j.putCache(hostname, a.dest)
						return
					}
				}
			}()
			return "", errors.Join(errs...)
		}
	}
	return "", errors.Join(errs...)
}

// queryOnce asks a jump service, unless it had no address a short time ago.
func (j *JumpService) queryOnce(ctx context.Context, service, hostname string) (string, error) {
	key := service + " " + hostname
	if _, ok := j.getCached(key); ok {
		return "", errNoDestination
	}
	dest, err := j.query(ctx, service, hostname)
	for isTemporary(service, err) && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(jumpRetryDelay):
			dest, err = j.query(ctx, service, hostname)
		}
	}
	if errors.Is(err, errNoDestination) {
		j.putCache(key, "")
	}
	return dest, err
}

// isTemporary reports whether a new request to a jump service may work. Right
// after a start, connections time out and lookups of b32 addresses fail.
func isTemporary(service string, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || isUnresolved(err) && strings.Contains(service, ".b32.i2p/")
}

// ClearCache removes all cached entries.
func (j *JumpService) ClearCache() {
	j.mu.Lock()
	j.cache = make(map[string]jumpCacheEntry)
	j.mu.Unlock()
}

// CacheSize returns the number of entries currently in the cache.
func (j *JumpService) CacheSize() int {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return len(j.cache)
}

// URL returns the configured jump service endpoint URL.
func (j *JumpService) URL() string {
	return j.url
}

// getCached returns the cached destination for a hostname if it exists
// and hasn't expired.
func (j *JumpService) getCached(hostname string) (string, bool) {
	j.mu.RLock()
	entry, ok := j.cache[hostname]
	j.mu.RUnlock()
	if !ok {
		return "", false
	}
	if time.Now().After(entry.expiresAt) {
		// Expired — remove lazily
		j.mu.Lock()
		delete(j.cache, hostname)
		j.mu.Unlock()
		return "", false
	}
	return entry.destination, true
}

// putCache stores a resolved destination in the cache.
// Evicts oldest entries if the cache exceeds maxCacheEntries.
func (j *JumpService) putCache(hostname, destination string) {
	j.mu.Lock()
	defer j.mu.Unlock()

	// Skip caching if TTL is non-positive
	if j.cacheTTL <= 0 {
		return
	}

	// Simple eviction: if at capacity, clear the entire cache.
	// A more sophisticated LRU isn't warranted for typical usage
	// (hundreds of unique hostnames at most).
	if len(j.cache) >= maxCacheEntries {
		j.cache = make(map[string]jumpCacheEntry)
	}

	ttl := j.cacheTTL
	if destination == "" {
		ttl = min(ttl, unknownTTL)
	}
	j.cache[hostname] = jumpCacheEntry{
		destination: destination,
		expiresAt:   time.Now().Add(ttl),
	}
}

// maxResponseBody limits how much data we read from the jump service
// to prevent abuse or accidental large responses. The page of reg.i2p has the
// address after 15 KB.
const maxResponseBody = 64 << 10

// query sends an HTTP GET to the jump service and parses the response.
//
// Jump services typically respond with either:
//   - A redirect (302) to the resolved base32 address
//   - A plain-text body containing the base64 destination
//   - An error page if the hostname is unknown
//
// This implementation handles all three cases.
func (j *JumpService) query(ctx context.Context, service, hostname string) (string, error) {
	reqURL := service + "?a=" + hostname
	if strings.HasSuffix(service, "/") || strings.HasSuffix(service, "=") {
		reqURL = service + hostname
	}

	// Build request manually to avoid following redirects automatically.
	// Jump services often respond with a 302 redirect to the resolved
	// address, which we want to capture rather than follow.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	// stats.i2p only completes a compressed answer when the connection closes.
	req.Header.Set("Accept-Encoding", "identity")

	// Snapshot the client pointer under lock to avoid racing with SetClient.
	j.mu.RLock()
	clientSnapshot := j.client
	j.mu.RUnlock()

	// Use a client that doesn't follow redirects so we can inspect
	// the Location header for the resolved address.
	noRedirectClient := *clientSnapshot
	noRedirectClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("jump service request failed: %w", err)
	}
	defer resp.Body.Close()

	return parseJumpResponse(resp, hostname)
}

// parseJumpResponse extracts the resolved destination from a jump
// service HTTP response. Handles redirects, plain text bodies,
// and error responses.
func parseJumpResponse(resp *http.Response, hostname string) (string, error) {
	switch resp.StatusCode {
	case http.StatusFound, http.StatusMovedPermanently:
		return parseJumpRedirect(resp)
	case http.StatusOK:
		return parseJumpBody(resp, hostname)
	default:
		return "", fmt.Errorf("%w: status %d for %s", errNoDestination, resp.StatusCode, hostname)
	}
}

// parseJumpRedirect extracts the destination from a redirect Location header.
func parseJumpRedirect(resp *http.Response) (string, error) {
	location := resp.Header.Get("Location")
	if location == "" {
		return "", fmt.Errorf("jump service returned redirect without Location header")
	}
	dest := extractHostFromURL(location)
	if dest == "" {
		return "", fmt.Errorf("could not extract destination from redirect: %s", location)
	}
	return dest, nil
}

// parseJumpBody reads the response body and extracts the destination. It stops
// at an address helper link, as stats.i2p can keep the connection open after it.
func parseJumpBody(resp *http.Response, hostname string) (string, error) {
	reader := bufio.NewReader(io.LimitReader(resp.Body, maxResponseBody))
	var body strings.Builder
	var dest string
	for {
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("failed to read jump service response: %w", err)
		}
		body.WriteString(line)
		if dest = parseAddressHelper(line); dest != "" {
			break
		}
		if err == io.EOF {
			dest = parseDestinationFromBody(body.String(), hostname)
			break
		}
	}
	if dest == "" {
		return "", fmt.Errorf("%w for %s", errNoDestination, hostname)
	}
	if strings.HasSuffix(dest, ".b32.i2p") {
		return dest, nil
	}
	// Garlic only dials .i2p addresses.
	addr, err := i2pkeys.NewI2PAddrFromString(dest)
	if err != nil {
		return "", fmt.Errorf("jump service returned an invalid destination for %s: %w", hostname, err)
	}
	return addr.Base32(), nil
}

// parseAddressHelper returns the address in a link like
// http://hostname/?i2paddresshelper=destination, or "" if there is none.
func parseAddressHelper(line string) string {
	_, helper, _ := strings.Cut(line, "i2paddresshelper=")
	if end := strings.IndexAny(helper, "&#\"'<> \r\n"); end >= 0 {
		helper = helper[:end]
	}
	helper, _ = url.PathUnescape(helper)
	return helper
}

// parseDestinationFromBody tries to extract a base64 I2P destination
// from the jump service response body. Jump services may return:
//   - Just the base64 destination string
//   - "hostname=base64destination" format
//   - An HTML page with the destination embedded
func parseDestinationFromBody(body, hostname string) string {
	body = strings.TrimSpace(body)

	// Format: "hostname=base64destination"
	if strings.Contains(body, "=") {
		parts := strings.SplitN(body, "=", 2)
		if len(parts) == 2 {
			dest := strings.TrimSpace(parts[1])
			if isI2PDestination(dest) {
				return dest
			}
		}
	}

	// Format: plain base64 destination
	if isI2PDestination(body) {
		return body
	}

	return scanLinesForDestination(body)
}

// scanLinesForDestination scans multi-line/HTML content for an I2P base64 destination.
func scanLinesForDestination(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if isI2PDestination(line) {
			return line
		}
	}
	return ""
}

// isI2PDestination checks if a string looks like a valid I2P base64
// destination. I2P destinations are 516+ character base64 strings
// ending with "AAAA" (the null certificate).
func isI2PDestination(s string) bool {
	s = strings.TrimSpace(s)
	// I2P destinations are at least 516 characters of base64
	if len(s) < 516 {
		return false
	}
	// Must end with the I2P destination suffix
	if !strings.HasSuffix(s, "AAAA") {
		return false
	}
	// Basic base64 character check
	for _, c := range s {
		if !isBase64Char(c) {
			return false
		}
	}
	return true
}

// isBase64Char reports whether c is a valid base64 character.
func isBase64Char(c rune) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '+' || c == '/' || c == '=' ||
		c == '-' || c == '~' // I2P uses modified base64
}

// extractHostFromURL extracts the hostname from a URL string.
// Used to parse redirect Location headers from jump services.
func extractHostFromURL(rawURL string) string {
	// Remove scheme
	if idx := strings.Index(rawURL, "://"); idx >= 0 {
		rawURL = rawURL[idx+3:]
	}
	// Remove path
	if idx := strings.Index(rawURL, "/"); idx >= 0 {
		rawURL = rawURL[:idx]
	}
	// Remove port
	return stripPort(rawURL)
}

// stripPort removes the :port suffix from a host string if present.
func stripPort(host string) string {
	if idx := strings.LastIndex(host, ":"); idx >= 0 {
		return host[:idx]
	}
	return host
}
