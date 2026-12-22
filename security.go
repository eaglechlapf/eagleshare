package main

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pbkdf2Iterations = 600_000
	sessionLifetime  = 7 * 24 * time.Hour
	unlockLifetime   = 12 * time.Hour
	deviceLifetime   = 365 * 24 * time.Hour
	maxSessions      = 100
	maxHashWaiting   = 20
	maxConnections   = 1000
	maxPerClient     = 100
	maxLimiterKeys   = 10_000
	maxHeaderLines   = 100
)

// randomID returns 128 bits of randomness as 26 URL-safe characters.
func randomID() string { return strings.ToLower(rand.Text()) }

// Password checks are slow on purpose. hashSlots bounds how many run at the
// same time and hashQueue how many may wait, so nobody can pile them up.
var (
	hashSlots = make(chan struct{}, 2)
	hashQueue = make(chan struct{}, maxHashWaiting)
	errBusy   = errors.New("too many password checks at the same time")
)

func derive(ctx context.Context, password string, salt []byte, iterations int) ([]byte, error) {
	select {
	case hashQueue <- struct{}{}:
		defer func() { <-hashQueue }()
	default:
		return nil, errBusy
	}
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return pbkdf2.Key(sha256.New, password, salt, iterations, 32)
}

func hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := derive(ctx, password, salt, pbkdf2Iterations)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func verifyPassword(ctx context.Context, hash, password string) (bool, error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false, errors.New("unknown password format")
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil {
		return false, err
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false, err
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false, err
	}
	got, err := derive(ctx, password, salt, iterations)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func equalSecret(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// sessions holds the admin logins. They live in memory only: a restart signs
// the admin out, and signing out really ends the session.
type sessions struct {
	mu sync.Mutex
	m  map[[32]byte]time.Time // hash of the token -> expiry
}

func (s *sessions) create() string {
	token := randomID()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var oldest [32]byte
	var oldestExpiry time.Time
	for k, exp := range s.m {
		if now.After(exp) {
			delete(s.m, k)
		} else if oldestExpiry.IsZero() || exp.Before(oldestExpiry) {
			oldest, oldestExpiry = k, exp
		}
	}
	if len(s.m) >= maxSessions {
		delete(s.m, oldest)
	}
	s.m[sha256.Sum256([]byte(token))] = now.Add(sessionLifetime)
	return token
}

func (s *sessions) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[sha256.Sum256([]byte(token))]
	return ok && time.Now().Before(exp)
}

func (s *sessions) remove(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, sha256.Sum256([]byte(token)))
}

// limiter allows a number of password attempts per key and window. An attempt
// is counted before the password is checked, so parallel requests cannot slip
// past it.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	m      map[string]*attempts
}

type attempts struct {
	count int
	reset time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, m: map[string]*attempts{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	a := l.m[key]
	if a == nil || now.After(a.reset) {
		if len(l.m) >= maxLimiterKeys {
			l.makeRoom(now)
		}
		a = &attempts{reset: now.Add(l.window)}
		l.m[key] = a
	}
	a.count++
	return a.count <= l.max
}

// makeRoom forgets callers that are not blocked. Turning new callers away
// instead would let an attacker with many addresses lock everybody out.
func (l *limiter) makeRoom(now time.Time) {
	for k, v := range l.m {
		if now.After(v.reset) || v.count < l.max {
			delete(l.m, k)
		}
	}
	for k := range l.m {
		if len(l.m) < maxLimiterKeys {
			break
		}
		delete(l.m, k)
	}
}

func (l *limiter) clear(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}

// clientKey identifies the caller for rate limiting.
func (a *app) clientKey(r *http.Request) string {
	ip, _ := parseIP(r.RemoteAddr)
	if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
		if a.cfg.TrustProxy {
			// The last entry was added by the proxy itself; earlier ones are
			// whatever the client claimed.
			parts := strings.Split(values[len(values)-1], ",")
			if forwarded, ok := parseIP(strings.TrimSpace(parts[len(parts)-1])); ok {
				ip = forwarded
			}
		} else {
			a.proxyHint.Do(func() {
				log.Print("NOTE: A request carried X-Forwarded-For, which is ignored without TRUST_PROXY. " +
					"Set TRUST_PROXY=true only if EagleShare can be reached through a reverse proxy and in no other way.")
			})
		}
	}
	return addressKey(ip)
}

// addressKey treats an IPv6 /64 as one caller, because that is what a single
// connection usually gets.
func addressKey(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		p, _ := ip.Prefix(64)
		return p.String()
	}
	return ip.String()
}

// parseIP accepts "ip" and "ip:port".
func parseIP(s string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr(), true
	}
	ip, err := netip.ParseAddr(s)
	return ip, err == nil
}

// allowLogin counts an attempt to sign in. A browser that signed in before has
// its own count, so strangers cannot lock the admin out even if all
// visitors seem to share one address, as they do with Docker on Windows.
func (a *app) allowLogin(r *http.Request) (key string, ok bool) {
	if c, err := r.Cookie(deviceCookie); err == nil {
		id, _, _ := strings.Cut(c.Value, ".")
		if id != "" && hmac.Equal([]byte(c.Value), []byte(a.deviceToken(id))) {
			key = "device " + id
			return key, a.loginLimit.allow(key)
		}
	}
	// The total stops guessing that is spread over many addresses.
	key = a.clientKey(r)
	return key, a.loginLimit.allow(key) && a.loginTotal.allow("")
}

func (a *app) deviceToken(id string) string {
	mac := hmac.New(sha256.New, a.store.snapshot().DeviceKey)
	mac.Write([]byte("device\n" + id))
	return id + "." + hex.EncodeToString(mac.Sum(nil))
}

// limitListener accepts at most max connections at a time. The rest wait in
// the backlog of the operating system, where they cost us nothing. A single
// public address gets at most perClient of them. Private addresses are exempt,
// because a proxy or Docker itself may stand there for all visitors.
func limitListener(l net.Listener, max, perClient int) *limitedListener {
	return &limitedListener{Listener: l, slots: make(chan struct{}, max), perClient: perClient, clients: map[string]int{}}
}

type limitedListener struct {
	net.Listener
	slots     chan struct{}
	perClient int
	mu        sync.Mutex
	clients   map[string]int
}

func (l *limitedListener) Accept() (net.Conn, error) {
	l.slots <- struct{}{}
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			<-l.slots
			return nil, err
		}
		key := connectionKey(c.RemoteAddr().String())
		if !l.enter(key) {
			c.Close()
			continue
		}
		return &limitedConn{Conn: c, release: sync.OnceFunc(func() { l.leave(key) })}, nil
	}
}

func (l *limitedListener) enter(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if key != "" && l.clients[key] >= l.perClient {
		return false
	}
	if key != "" {
		l.clients[key]++
	}
	return true
}

func (l *limitedListener) leave(key string) {
	l.mu.Lock()
	if key != "" {
		if l.clients[key]--; l.clients[key] <= 0 {
			delete(l.clients, key)
		}
	}
	l.mu.Unlock()
	<-l.slots
}

// connectionKey returns "" for addresses without a limit of their own.
func connectionKey(remote string) string {
	ip, ok := parseIP(remote)
	if ip = ip.Unmap(); !ok || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return ""
	}
	return addressKey(ip)
}

// limitedConn also limits the header lines of each request. The size limit of
// the server is not enough: it allows thousands of tiny lines, and each of them
// takes many times its size in memory.
type limitedConn struct {
	net.Conn
	release func()

	lines     int  // of the current request so far
	started   bool // the first line has begun
	lineBegun bool // the current line is not empty so far
	inBody    bool // the header is complete
}

var errManyHeaders = errors.New("too many header lines")

func (c *limitedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	for _, b := range p[:n] {
		if c.inBody {
			break
		}
		switch b {
		case '\r':
		case '\n':
			c.inBody = c.started && !c.lineBegun
			c.lineBegun = false
			c.lines++
		default:
			c.started, c.lineBegun = true, true
		}
	}
	if c.lines > maxHeaderLines {
		return 0, errManyHeaders
	}
	return n, err
}

// expectNextRequest makes a connection count again once a request is done.
func expectNextRequest(c net.Conn, state http.ConnState) {
	if l, ok := c.(*limitedConn); ok && state == http.StateIdle {
		l.lines, l.started, l.lineBegun, l.inBody = 0, false, false, false
	}
}

func (c *limitedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}

func (a *app) isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(a.cfg.BaseURL, "https://") || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (a *app) setCookie(w http.ResponseWriter, r *http.Request, name, value, path string, sameSite http.SameSite, lifetime time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: a.isHTTPS(r), SameSite: sameSite, MaxAge: int(lifetime.Seconds())}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// unlockToken proves that the visitor entered the password of a share. The key
// is new on every start and never leaves the process.
func (a *app) unlockToken(g gate, expires int64) string {
	mac := hmac.New(sha256.New, a.unlockKey)
	fmt.Fprintf(mac, "%s\n%s\n%d", g.ID, g.Hash, expires)
	return strconv.FormatInt(expires, 10) + "." + hex.EncodeToString(mac.Sum(nil))
}

func (a *app) unlocked(r *http.Request, g gate) bool {
	if g.Hash == "" {
		return true
	}
	c, err := r.Cookie("eagleshare_unlock")
	if err != nil {
		return false
	}
	raw, _, _ := strings.Cut(c.Value, ".")
	expires, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || time.Now().Unix() >= expires {
		return false
	}
	return hmac.Equal([]byte(c.Value), []byte(a.unlockToken(g, expires)))
}

func (a *app) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cache-Control", "private, no-store")
		if a.isHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=15552000")
		}
		next.ServeHTTP(w, r)
	})
}
