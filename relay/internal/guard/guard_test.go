package guard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
)

type fakeResolver struct {
	results map[string][]net.IPAddr
	err     error
}

func (r fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.results[host], nil
}

func TestValidateAndResolve_AllowedRobloxQdmux(t *testing.T) {
	cfg := config.Default()
	res := fakeResolver{
		results: map[string][]net.IPAddr{
			"d9722aef4470b8cb09be85e2c0abe66e-0a2200a2-ec23.80741f22.qdmux.roblox.com": {
				{IP: net.ParseIP("128.116.31.34")},
			},
		},
	}

	raw := "https://d9722aef4470b8cb09be85e2c0abe66e-0a2200a2-ec23.80741f22.qdmux.roblox.com:60451/wt?X%2DRbx%2DCapabilities=102dc9c750f0188c&X-Rbx-Close-Reason=utf8-v1"
	u, addr, err := ValidateAndResolve(context.Background(), raw, cfg, res)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if addr != "128.116.31.34:60451" {
		t.Fatalf("unexpected addr: %q", addr)
	}
	if u.RawQuery != "X%2DRbx%2DCapabilities=102dc9c750f0188c&X-Rbx-Close-Reason=utf8-v1" {
		t.Fatalf("RawQuery was modified: %q", u.RawQuery)
	}
}

func TestValidateAndResolve_RejectsDisallowedHost(t *testing.T) {
	cfg := config.Default()
	res := fakeResolver{
		results: map[string][]net.IPAddr{
			"evil.example.com": {{IP: net.ParseIP("93.184.216.34")}},
		},
	}
	_, _, err := ValidateAndResolve(context.Background(), "https://evil.example.com:443/wt", cfg, res)
	if !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("expected ErrHostNotAllowed, got %v", err)
	}
}

func TestValidateAndResolve_RejectsNonHTTPSAndBadPorts(t *testing.T) {
	cfg := config.Default()
	res := fakeResolver{}
	cases := []string{
		"http://test.qdmux.roblox.com:443/wt",
		"ws://test.qdmux.roblox.com:443/wt",
		"https://user:pass@test.qdmux.roblox.com:443/wt",
		"https://test.qdmux.roblox.com:99999/wt",
		"https://test.qdmux.roblox.com./wt",
	}
	for _, tc := range cases {
		if _, _, err := ValidateAndResolve(context.Background(), tc, cfg, res); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("case %q: expected ErrInvalidURL, got %v", tc, err)
		}
	}
}

func TestValidateAndResolve_BlocksSSRFIPs(t *testing.T) {
	cfg := config.Default()
	blockedIPs := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.5",
		"192.168.1.10",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"::1",
		"fe80::1",
		"fc00::1",
	}
	for _, ip := range blockedIPs {
		addr := netip.MustParseAddr(ip)
		if !IsBlockedAddr(addr) {
			t.Fatalf("expected %s to be blocked", ip)
		}
		res := fakeResolver{
			results: map[string][]net.IPAddr{
				"test.qdmux.roblox.com": {{IP: net.ParseIP(ip)}},
			},
		}
		_, _, err := ValidateAndResolve(context.Background(), "https://test.qdmux.roblox.com:60451/wt", cfg, res)
		if !errors.Is(err, ErrBlockedIP) {
			t.Fatalf("ip %s: expected ErrBlockedIP, got %v", ip, err)
		}
	}
}

func TestValidateAndResolve_AllowPrivateIPsForTesting(t *testing.T) {
	cfg := config.Default()
	cfg.AllowPrivateIPs = true
	res := fakeResolver{
		results: map[string][]net.IPAddr{
			"local.qdmux.roblox.com": {{IP: net.ParseIP("127.0.0.1")}},
		},
	}
	_, addr, err := ValidateAndResolve(context.Background(), "https://local.qdmux.roblox.com:8443/wt", cfg, res)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if addr != "127.0.0.1:8443" {
		t.Fatalf("unexpected addr %q", addr)
	}
}
