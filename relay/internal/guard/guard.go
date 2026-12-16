package guard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
)

var (
	ErrInvalidURL     = errors.New("invalid WebTransport target URL")
	ErrHostNotAllowed = errors.New("target host is not in allowed suffixes")
	ErrBlockedIP      = errors.New("resolved target IP is blocked by SSRF policy")
	ErrNoResolvedIP   = errors.New("target host did not resolve to any IP address")
)

var (
	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix    = netip.MustParsePrefix("198.18.0.0/15")
	thisNetPrefix  = netip.MustParsePrefix("0.0.0.0/8")
	docV4Prefix1   = netip.MustParsePrefix("192.0.2.0/24")
	docV4Prefix2   = netip.MustParsePrefix("198.51.100.0/24")
	docV4Prefix3   = netip.MustParsePrefix("203.0.113.0/24")
	v6DiscardPref  = netip.MustParsePrefix("100::/64")
)

// Resolver abstracts DNS resolution for testing.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// ValidateAndResolve parses rawURL, enforces HTTPS + allowed host suffixes + valid port,
// resolves DNS, and checks every returned IP against SSRF rules.
// It returns the parsed *url.URL and a pinned host:port string using the validated IP.
func ValidateAndResolve(ctx context.Context, rawURL string, cfg *config.Config, resolver Resolver) (*url.URL, string, error) {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, "", fmt.Errorf("%w: scheme must be https", ErrInvalidURL)
	}
	if u.User != nil {
		return nil, "", fmt.Errorf("%w: userinfo not allowed", ErrInvalidURL)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.HasSuffix(host, ".") {
		return nil, "", fmt.Errorf("%w: invalid hostname", ErrInvalidURL)
	}

	portStr := u.Port()
	if portStr == "" {
		portStr = "443"
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, "", fmt.Errorf("%w: invalid port %q", ErrInvalidURL, portStr)
	}

	if !isHostAllowed(host, cfg.AllowedHostSuffixes) {
		return nil, "", fmt.Errorf("%w: %q", ErrHostNotAllowed, host)
	}

	// If host is already an IP literal, validate it directly.
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !cfg.AllowPrivateIPs && IsBlockedAddr(addr) {
			return nil, "", fmt.Errorf("%w: %s", ErrBlockedIP, addr.String())
		}
		return u, net.JoinHostPort(addr.String(), strconv.Itoa(port)), nil
	}

	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, "", fmt.Errorf("DNS lookup failed for %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, "", fmt.Errorf("%w: %q", ErrNoResolvedIP, host)
	}

	var chosen netip.Addr
	var haveChosen bool
	for _, ipAddr := range ips {
		addr, ok := netip.AddrFromSlice(ipAddr.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if !cfg.AllowPrivateIPs && IsBlockedAddr(addr) {
			return nil, "", fmt.Errorf("%w: %s (%s)", ErrBlockedIP, host, addr.String())
		}
		if !haveChosen || (chosen.Is6() && addr.Is4()) {
			chosen = addr
			haveChosen = true
		}
	}
	if !haveChosen {
		return nil, "", fmt.Errorf("%w: %q", ErrNoResolvedIP, host)
	}

	return u, net.JoinHostPort(chosen.String(), strconv.Itoa(port)), nil
}

func isHostAllowed(host string, suffixes []string) bool {
	for _, raw := range suffixes {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if s == "*" {
			return true
		}
		if strings.HasPrefix(s, ".") {
			exact := strings.TrimPrefix(s, ".")
			if host == exact || strings.HasSuffix(host, s) {
				return true
			}
		} else {
			if host == s || strings.HasSuffix(host, "."+s) {
				return true
			}
		}
	}
	return false
}

// IsBlockedAddr returns true if addr is loopback, private, link-local, multicast,
// unspecified, CGNAT, or otherwise unsafe for outbound relay dialing.
func IsBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return true
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		if cgnatPrefix.Contains(addr) ||
			benchPrefix.Contains(addr) ||
			thisNetPrefix.Contains(addr) ||
			docV4Prefix1.Contains(addr) ||
			docV4Prefix2.Contains(addr) ||
			docV4Prefix3.Contains(addr) {
			return true
		}
	}
	if addr.Is6() {
		if v6DiscardPref.Contains(addr) {
			return true
		}
	}
	return false
}
