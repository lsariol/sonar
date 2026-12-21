// Package checks checks public addresses from outside, connecting only to addresses it verified are public.
package checks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	timeout   = 5 * time.Second
	slowAfter = 2 * time.Second
	maxBody   = 64 << 10
)

// Outcome is how one check went.
type Outcome string

const (
	OK     Outcome = "ok"     // answered 2xx or 3xx in time
	Slow   Outcome = "slow"   // answered correctly, but slower than 2 s
	Failed Outcome = "failed" // 4xx, 5xx, timeout, DNS, connection or TLS error
)

// Result is one check of one address.
type Result struct {
	At      time.Time
	Outcome Outcome
	Status  int           // the HTTP status; 0 without an answer
	Latency time.Duration // until the answer was read; 0 without one
	Phases  Phases        // where Latency went; zero without an answer
	Error   string
	Refused bool // never contacted: the address isn't a public one
}

// Phases splits an answered check's time: a slow DNS or connect is the network, a slow wait the site.
type Phases struct {
	DNS     time.Duration // looking up the address
	Connect time.Duration // opening the connection
	TLS     time.Duration // the TLS handshake
	Wait    time.Duration // from the connection being ready to the answer's first byte
	Read    time.Duration // reading the rest of the answer
}

// timing marks when each phase of one check ended; the dialer and the trace fill it in.
type timing struct {
	mu                             sync.Mutex
	dnsStart, dnsDone, connectDone time.Time
	tlsStart, tlsDone, firstByte   time.Time
}

type timingKey struct{}

func (t *timing) mark(at *time.Time) {
	t.mu.Lock()
	*at = time.Now()
	t.mu.Unlock()
}

// phases is the time between marks; a phase whose marks are missing is zero.
func (t *timing) phases(end time.Time) Phases {
	t.mu.Lock()
	defer t.mu.Unlock()
	between := func(from, to time.Time) time.Duration {
		if from.IsZero() || to.IsZero() || to.Before(from) {
			return 0
		}
		return to.Sub(from)
	}
	ready := t.tlsDone
	if ready.IsZero() {
		ready = t.connectDone
	}
	return Phases{DNS: between(t.dnsStart, t.dnsDone), Connect: between(t.dnsDone, t.connectDone),
		TLS: between(t.tlsStart, t.tlsDone), Wait: between(ready, t.firstByte), Read: between(t.firstByte, end)}
}

// Validate says why a public-url label can't be checked: https on 443, to a public hostname.
func Validate(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil:
		return nil, errors.New("isn't a URL")
	case u.Scheme != "https":
		return nil, errors.New("must start with https://")
	case u.User != nil:
		return nil, errors.New("mustn't contain a user or password")
	case u.Port() != "" && u.Port() != "443":
		return nil, errors.New("may only use port 443")
	case u.Hostname() == "":
		return nil, errors.New("has no hostname")
	}
	if err := publicHost(strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))); err != nil {
		return nil, err
	}
	return u, nil
}

// Hostname normalizes a bare hostname from a label and says why it isn't a public one.
func Hostname(raw string) (string, error) {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if len(host) > 253 {
		return "", errors.New("is longer than 253 characters")
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel(label) {
			return "", errors.New("must be a hostname such as www.plop.mobasity.com: letters, digits and hyphens, no scheme, port or path")
		}
	}
	if err := publicHost(host); err != nil {
		return "", err
	}
	return host, nil
}

// publicHost refuses IP addresses and internal names.
func publicHost(host string) error {
	if _, err := netip.ParseAddr(host); err == nil {
		return errors.New("must use a hostname, not an IP address")
	}
	if !strings.Contains(host, ".") || internalName(host) {
		return errors.New("must be a public hostname such as plop.mobasity.com, not an internal name")
	}
	return nil
}

// hostLabel reports whether s is one DNS label: 1 to 63 letters, digits or inner hyphens.
func hostLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// maxCheckPath is the longest check-path label Sonar accepts.
const maxCheckPath = 256

// Target is the address to check: the public URL, with the check path in place of its own when set.
func Target(publicURL, checkPath string) (string, error) {
	u, err := Validate(publicURL)
	if err != nil {
		return "", err
	}
	checkPath = strings.TrimSpace(checkPath)
	if checkPath == "" {
		return u.String(), nil
	}
	p, err := url.Parse(checkPath)
	switch {
	case len(checkPath) > maxCheckPath:
		return "", fmt.Errorf("check path is longer than %d characters", maxCheckPath)
	case err != nil:
		return "", errors.New("check path isn't a URL path")
	case p.Scheme != "" || p.Host != "" || strings.HasPrefix(checkPath, "//"):
		return "", errors.New("check path must be a path such as /healthz, not a full address: the host comes from the public-url label")
	case !strings.HasPrefix(p.Path, "/"):
		return "", errors.New("check path must start with /")
	case p.Fragment != "" || strings.Contains(checkPath, "#"):
		return "", errors.New("check path mustn't contain #")
	}
	u.Path, u.RawPath, u.RawQuery = p.Path, p.RawPath, p.RawQuery
	return u.String(), nil
}

func internalName(host string) bool {
	for _, suffix := range []string{".local", ".internal", ".lan", ".home", ".localhost", ".localdomain"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// nonPublic are ranges netip doesn't cover: CGNAT, benchmarking, documentation, reserved, NAT64.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// Public reports whether a is an address on the public internet.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Resolver looks up a hostname's addresses (net.DefaultResolver).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Checker runs outside checks.
type Checker struct {
	client    *http.Client
	userAgent string
	resolver  Resolver
	allowed   func(netip.Addr) bool
	slowAfter time.Duration
	port      string // tests only: dial this port instead of the URL's
}

// New returns a checker that identifies itself with Sonar's version.
func New(version string) *Checker {
	return newChecker(version, net.DefaultResolver, Public, nil)
}

func newChecker(version string, r Resolver, allowed func(netip.Addr) bool, tlsConfig *tls.Config) *Checker {
	c := &Checker{
		userAgent: "Sonar/" + version + " (status check; +https://mobasity.com/status)",
		resolver:  r,
		allowed:   allowed,
		slowAfter: slowAfter,
	}
	c.client = &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            c.dial,
			TLSClientConfig:        tlsConfig,
			TLSHandshakeTimeout:    timeout,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 64 << 10,
			ForceAttemptHTTP2:      true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

// refusedError is a hostname that resolved to an address that isn't public.
type refusedError struct {
	host string
	addr netip.Addr
}

func (e refusedError) Error() string {
	return fmt.Sprintf("%s resolves to %s, which isn't a public address, so it wasn't contacted", e.host, e.addr)
}

// dial connects only to an address it just verified is public, so DNS can't change in between.
func (c *Checker) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if c.port != "" {
		port = c.port
	}
	portNum, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("port %q: %w", port, err)
	}

	tm, _ := ctx.Value(timingKey{}).(*timing)
	if tm != nil {
		tm.mark(&tm.dnsStart)
	}
	addrs, err := c.resolver.LookupNetIP(ctx, "ip", host)
	if tm != nil {
		tm.mark(&tm.dnsDone)
	}
	if err != nil {
		return nil, fmt.Errorf("DNS: %w", err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("DNS: %s has no addresses", host)
	}
	for _, a := range addrs {
		if !c.allowed(a) {
			return nil, refusedError{host: host, addr: a}
		}
	}

	var d net.Dialer
	var lastErr error
	for _, a := range addrs {
		conn, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(a.Unmap(), uint16(portNum)).String())
		if err == nil {
			if tm != nil {
				tm.mark(&tm.connectDone)
			}
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Check fetches raw once, as a visitor would, without following redirects.
func (c *Checker) Check(ctx context.Context, raw string) Result {
	start := time.Now()
	r := Result{At: start.UTC(), Outcome: Failed}

	u, err := Validate(raw)
	if err != nil {
		r.Error, r.Refused = "label "+err.Error(), true
		return r
	}
	tm := &timing{}
	ctx = httptrace.WithClientTrace(context.WithValue(ctx, timingKey{}, tm), &httptrace.ClientTrace{
		TLSHandshakeStart:    func() { tm.mark(&tm.tlsStart) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { tm.mark(&tm.tlsDone) },
		GotFirstResponseByte: func() { tm.mark(&tm.firstByte) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		var refused refusedError
		r.Refused = errors.As(err, &refused)
		r.Error = describe(err)
		return r
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	resp.Body.Close()
	end := time.Now()
	r.Latency = end.Sub(start)
	r.Phases = tm.phases(end)
	r.Status = resp.StatusCode

	switch {
	case resp.StatusCode < 200 || resp.StatusCode >= 400:
		// Go's wording, not the site's: a status line can carry anything.
		r.Error = fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	case readErr != nil:
		r.Error = "reading the answer: " + describe(readErr)
	case r.Latency > c.slowAfter:
		r.Outcome = Slow
	default:
		r.Outcome = OK
	}
	return r
}

// describe is err without Go's "Get <url>:" prefix, and timeouts said plainly.
func describe(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return fmt.Sprintf("no answer within %s", timeout)
		}
		err = ue.Err
	}
	return err.Error()
}
