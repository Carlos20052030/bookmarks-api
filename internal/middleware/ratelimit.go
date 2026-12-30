package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Carlos20052030/bookmarks-api/internal/config"
)

// bucket is a token bucket for one key (IP, email, etc).
type bucket struct {
	tokens     float64
	lastRefill time.Time
}

// Limiter implements a token-bucket rate limiter keyed by an arbitrary
// string. Safe for concurrent use. Buckets are cleaned lazily by a
// background goroutine.
type Limiter struct {
	mu       sync.Mutex
	buckets  map[string]*bucket
	capacity float64
	refill   float64
	interval time.Duration
}

// NewLimiter creates a limiter with the given burst capacity and refill
// rate (tokens per second).
func NewLimiter(capacity int, tokensPerSecond float64) *Limiter {
	return &Limiter{
		buckets:  make(map[string]*bucket),
		capacity: float64(capacity),
		refill:   tokensPerSecond,
		interval: 5 * time.Minute,
	}
}

// Allow reports whether the request for key may proceed. When it returns
// false, retryAfter is the minimum time before the next token is available.
func (l *Limiter) Allow(key string) (allowed bool, retryAfter time.Duration) {
	now := time.Now()

	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.capacity, lastRefill: now}
		l.buckets[key] = b
	} else {
		elapsed := now.Sub(b.lastRefill).Seconds()
		b.tokens += elapsed * l.refill
		if b.tokens > l.capacity {
			b.tokens = l.capacity
		}
		b.lastRefill = now
	}

	if b.tokens < 1 {
		missing := 1 - b.tokens
		wait := time.Duration(missing/l.refill*1000) * time.Millisecond
		return false, wait
	}

	b.tokens--
	return true, 0
}

// StartCleaner runs a goroutine that removes idle buckets until ctx is
// cancelled. Buckets untouched for 2x interval are dropped.
func (l *Limiter) StartCleaner(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(l.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				l.cleanup()
			}
		}
	}()
}

func (l *Limiter) cleanup() {
	cutoff := time.Now().Add(-2 * l.interval)

	l.mu.Lock()
	defer l.mu.Unlock()
	for k, b := range l.buckets {
		if b.lastRefill.Before(cutoff) {
			delete(l.buckets, k)
		}
	}
}

// --- keys ---

var trustedProxies atomic.Pointer[[]netip.Prefix]

func init() {
	defaults := config.DefaultTrustedProxies()
	trustedProxies.Store(&defaults)
}

// ParseTrustedProxies parses a comma-separated list of trusted proxy IPs or
// CIDRs, defaulting to loopback (127.0.0.1/32, ::1/128) when empty.
func ParseTrustedProxies(raw string) ([]netip.Prefix, error) {
	return config.ParseTrustedProxies(raw)
}

// SetTrustedProxies configures the proxy prefixes trusted to supply
// X-Forwarded-For headers. Passing an empty slice resets to loopback defaults.
func SetTrustedProxies(prefixes []netip.Prefix) {
	if len(prefixes) == 0 {
		defaults := config.DefaultTrustedProxies()
		trustedProxies.Store(&defaults)
		return
	}
	normalized := make([]netip.Prefix, len(prefixes))
	for i, p := range prefixes {
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		normalized[i] = p.Masked()
	}
	trustedProxies.Store(&normalized)
}

func isTrustedProxy(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range *trustedProxies.Load() {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// KeyFunc extracts the rate-limit key from a request. Return "" to skip
// limiting for that request.
type KeyFunc func(*http.Request) string

// IPKey returns the client's IP address as a rate-limit key. IPv4
// addresses are used as-is. IPv6 addresses are collapsed to their /64
// prefix so a single client cannot bypass limits by rotating through its
// own range (a /64 contains billions of addresses).
//
// X-Forwarded-For is trusted only when the immediate peer (r.RemoteAddr)
// belongs to the configured trusted proxy prefixes (defaulting to loopback:
// 127.0.0.1/32 and ::1/128). Untrusted peers cannot spoof X-Forwarded-For,
// and X-Real-IP is always ignored.
func IPKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	remoteIP := parseIP(host)
	if remoteIP == nil {
		return host
	}
	if isTrustedProxy(remoteIP) {
		if forwardedIP := extractForwardedIP(r); forwardedIP != nil {
			return normalizeIP(forwardedIP)
		}
	}
	return normalizeIP(remoteIP)
}

// extractForwardedIP parses the client IP from X-Forwarded-For. If multiple
// values exist, it inspects the rightmost entry (the hop written by the
// trusted reverse proxy). Returns nil when missing or invalid.
func extractForwardedIP(r *http.Request) net.IP {
	vals := r.Header.Values("X-Forwarded-For")
	if len(vals) == 0 {
		return nil
	}
	raw := vals[len(vals)-1]
	if idx := strings.LastIndex(raw, ","); idx >= 0 {
		raw = raw[idx+1:]
	}
	return parseIP(raw)
}

// parseIP parses an IP string after trimming whitespace and stripping an
// optional port or IPv6 brackets.
func parseIP(raw string) net.IP {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	return net.ParseIP(s)
}

// normalizeIP returns a string form of the IP suitable for use as a
// rate-limit key. IPv4 addresses are returned as-is; IPv6 addresses are
// masked to their /64 prefix. This follows the convention used by AWS and
// Cloudflare for per-client accounting.
func normalizeIP(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	v6 := ip.To16()
	if v6 == nil {
		return ip.String()
	}
	masked := make(net.IP, net.IPv6len)
	copy(masked, v6)
	for i := 8; i < 16; i++ {
		masked[i] = 0
	}
	return masked.String()
}

// EmailKeyFromBody extracts the "email" field from a JSON request body and
// returns it as a rate-limit key, prefixed with "email:" to avoid colliding
// with IP keys in the same limiter. The body is buffered and restored so
// the downstream handler can read it again.
//
// Returns "" when the body is missing, too large, or not JSON with an
// email field. In those cases the caller skips the email-based check and
// lets the handler produce the appropriate error.
func EmailKeyFromBody(r *http.Request) string {
	if r.Body == nil || r.ContentLength > maxBodyBytes {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return ""
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))

	var req struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" {
		return ""
	}
	return "email:" + email
}

const maxBodyBytes = 4096

// --- middleware ---

// RateLimit returns a middleware that limits requests per key. When the
// limit is exceeded, it replies 429 with Retry-After and does not call
// the next handler. A key of "" skips limiting for that request.
func RateLimit(limiter *Limiter, keyFn KeyFunc) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := keyFn(r)
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}

			allowed, retryAfter := limiter.Allow(key)
			if !allowed {
				seconds := int(retryAfter.Seconds())
				if seconds < 1 {
					seconds = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"too_many_requests"}`))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}