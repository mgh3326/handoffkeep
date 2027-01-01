// Package filelink holds the short-lived in-memory download links behind /f/.
package filelink

import (
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// TTL is how long one link lives. The end instant itself is expired.
	TTL = 10 * time.Minute
	// MaxLive bounds the process-memory map. A full map makes the caller fall
	// back to the object-store URL instead of evicting a live link.
	MaxLive  = 10000
	tokenLen = 16
	// alphabet is 0-9 a-z without i, l, o and u: 32 values, so five random
	// bits select one without rejection or bias.
	alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
)

// ParseOrigin validates HANDOFFKEEP_FILE_LINK_ORIGIN. The empty setting is
// off; a nonempty one is exactly an https origin, with no path (not even
// "/"), query, fragment or user part.
func ParseOrigin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" {
		return "", errors.New("HANDOFFKEEP_FILE_LINK_ORIGIN must be an https origin with no path, query, fragment or user part")
	}
	return "https://" + u.Host, nil
}

type link struct {
	sha256  string
	expires time.Time
}

// Links is the serve process's in-memory token table. A restart drops it,
// which is part of the link contract.
type Links struct {
	origin string
	now    func() time.Time
	mu     sync.Mutex
	links  map[string]link
}

// New builds a table for an origin already accepted by ParseOrigin. A nil
// clock uses the wall clock; an injected one must already return UTC.
func New(origin string, now func() time.Time) *Links {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Links{origin: origin, now: now, links: map[string]link{}}
}

func (l *Links) clock() time.Time {
	return l.now().UTC()
}

// Create mints and stores one token for sha256. ok is false when MaxLive
// unexpired links are already held; the caller then uses its ordinary
// object-store answer. Expired rows are dropped here, as the contract bounds
// only live links.
func (l *Links) Create(sha256 string) (shortURL string, ok bool, err error) {
	expires := l.clock().Add(TTL)
	for {
		token, err := mintToken()
		if err != nil {
			return "", false, err
		}
		l.mu.Lock()
		l.dropExpiredLocked(l.clock())
		if len(l.links) >= MaxLive {
			l.mu.Unlock()
			return "", false, nil
		}
		if _, exists := l.links[token]; exists {
			l.mu.Unlock()
			continue
		}
		l.links[token] = link{sha256: sha256, expires: expires}
		l.mu.Unlock()
		return l.origin + "/f/" + token, true, nil
	}
}

func (l *Links) dropExpiredLocked(now time.Time) {
	for token, x := range l.links {
		if !x.expires.After(now) {
			delete(l.links, token)
		}
	}
}

// LookupResult is how a presented token read ended before the attachment row
// is consulted.
type LookupResult int

const (
	LookupOK LookupResult = iota
	// LookupChanged means the shape or check character is wrong: the text was
	// altered, not merely old.
	LookupChanged
	// LookupExpired means the token is well-formed but unknown or past its
	// expiry. Unknown and expired share one answer deliberately.
	LookupExpired
)

// LookupHit is one live token's row. Expires lets the download route bound
// the object-store URL it signs by the short link's own end.
type LookupHit struct {
	SHA256  string
	Expires time.Time
}

// Lookup reads a token. ASCII upper case is accepted as its lower-case form;
// the stored table is lower-case only.
func (l *Links) Lookup(token string) (LookupHit, LookupResult) {
	normalized, ok := parseToken(token)
	if !ok {
		return LookupHit{}, LookupChanged
	}
	l.mu.Lock()
	x, found := l.links[normalized]
	if !found || !x.expires.After(l.clock()) {
		l.mu.Unlock()
		return LookupHit{}, LookupExpired
	}
	l.mu.Unlock()
	return LookupHit{SHA256: x.sha256, Expires: x.expires}, LookupOK
}

// mintToken returns fifteen random alphabet characters plus their check
// character.
func mintToken() (string, error) {
	var random [tokenLen - 1]byte
	if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
		return "", err
	}
	values := make([]int, tokenLen-1)
	for i, b := range random {
		values[i] = int(b & 31)
	}
	out := make([]byte, tokenLen)
	for i, value := range values {
		out[i] = alphabet[value]
	}
	out[tokenLen-1] = alphabet[checksum(values)]
	return string(out), nil
}

// checksum weights positions by the odd numbers 1, 3, ..., 29. An odd weight
// is invertible modulo 32, so changing any one random character changes the
// sum; changing the check character itself makes it disagree.
func checksum(values []int) int {
	sum := 0
	for i, value := range values {
		sum = (sum + value*(2*i+1)) % 32
	}
	return sum
}

func parseToken(token string) (string, bool) {
	if len(token) != tokenLen {
		return "", false
	}
	normalized := strings.ToLower(token)
	if len(normalized) != tokenLen {
		return "", false
	}
	values := make([]int, tokenLen)
	for i := range tokenLen {
		value := strings.IndexByte(alphabet, normalized[i])
		if value < 0 {
			return "", false
		}
		values[i] = value
	}
	if values[tokenLen-1] != checksum(values[:tokenLen-1]) {
		return "", false
	}
	return normalized, true
}
