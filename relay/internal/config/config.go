package config

import (
	"flag"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultAllowedHostSuffixes limits relay targets to Roblox infrastructure by default.
var DefaultAllowedHostSuffixes = []string{
	".qdmux.roblox.com",
	".qdmux.roblox.net",
	".roblox.com",
}

// Config controls the relay server listener, security policy, and resource limits.
type Config struct {
	ListenAddr             string
	TLSCertFile            string
	TLSKeyFile             string
	AuthToken              string
	AllowedHostSuffixes    []string
	AllowPrivateIPs        bool
	SkipUpstreamCertVerify bool
	MaxSessions            int
	MaxStreamsPerSession   int
	DialTimeout            time.Duration
	IdleTimeout            time.Duration
	PublicURL              string
}

// Default returns a Config initialized from environment variables with safe defaults.
func Default() *Config {
	return &Config{
		ListenAddr:             envOrDefault("LISTEN_ADDR", ":8080"),
		TLSCertFile:            os.Getenv("TLS_CERT_FILE"),
		TLSKeyFile:             os.Getenv("TLS_KEY_FILE"),
		AuthToken:              os.Getenv("RELAY_AUTH_TOKEN"),
		AllowedHostSuffixes:    parseSuffixes(os.Getenv("ALLOWED_HOST_SUFFIXES")),
		AllowPrivateIPs:        envBool("ALLOW_PRIVATE_IPS", false),
		SkipUpstreamCertVerify: envBool("SKIP_UPSTREAM_CERT_VERIFY", false),
		MaxSessions:            envInt("MAX_SESSIONS", 64),
		MaxStreamsPerSession:   envInt("MAX_STREAMS_PER_SESSION", 1024),
		DialTimeout:            envDuration("DIAL_TIMEOUT", 15*time.Second),
		IdleTimeout:            envDuration("IDLE_TIMEOUT", 2*time.Minute),
		PublicURL:              strings.TrimRight(os.Getenv("RELAY_PUBLIC_URL"), "/"),
	}
}

// BindFlags registers CLI flags bound to c, using its current values as defaults.
func (c *Config) BindFlags(fs *flag.FlagSet) {
	fs.StringVar(&c.ListenAddr, "listen", c.ListenAddr, "HTTP/HTTPS listen address (env: LISTEN_ADDR)")
	fs.StringVar(&c.TLSCertFile, "tls-cert", c.TLSCertFile, "TLS certificate file path (env: TLS_CERT_FILE)")
	fs.StringVar(&c.TLSKeyFile, "tls-key", c.TLSKeyFile, "TLS private key file path (env: TLS_KEY_FILE)")
	fs.StringVar(&c.AuthToken, "token", c.AuthToken, "Optional shared auth token (env: RELAY_AUTH_TOKEN)")
	fs.BoolVar(&c.AllowPrivateIPs, "allow-private-ips", c.AllowPrivateIPs, "Allow private/loopback upstream IPs for testing (env: ALLOW_PRIVATE_IPS)")
	fs.BoolVar(&c.SkipUpstreamCertVerify, "skip-upstream-cert-verify", c.SkipUpstreamCertVerify, "Skip upstream TLS certificate verification when no hashes provided (env: SKIP_UPSTREAM_CERT_VERIFY)")
	fs.IntVar(&c.MaxSessions, "max-sessions", c.MaxSessions, "Maximum concurrent WebTransport sessions (env: MAX_SESSIONS)")
	fs.IntVar(&c.MaxStreamsPerSession, "max-streams", c.MaxStreamsPerSession, "Maximum concurrent streams per session (env: MAX_STREAMS_PER_SESSION)")
	fs.DurationVar(&c.DialTimeout, "dial-timeout", c.DialTimeout, "Upstream QUIC/HTTP3 dial timeout (env: DIAL_TIMEOUT)")
	fs.DurationVar(&c.IdleTimeout, "idle-timeout", c.IdleTimeout, "Idle session timeout (env: IDLE_TIMEOUT)")
	fs.StringVar(&c.PublicURL, "public-url", c.PublicURL, "Optional public URL shown on status page (env: RELAY_PUBLIC_URL)")

	var suffixesRaw string
	fs.StringVar(&suffixesRaw, "allowed-hosts", strings.Join(c.AllowedHostSuffixes, ","), "Comma-separated allowed host suffixes (env: ALLOWED_HOST_SUFFIXES)")
	// Note: caller can update AllowedHostSuffixes if suffixesRaw differs after fs.Parse.
	c.AllowedHostSuffixes = parseSuffixes(suffixesRaw)
}

// ParseFlags parses os.Args-style arguments onto a Config.
func ParseFlags(args []string) (*Config, error) {
	cfg := Default()
	fs := flag.NewFlagSet("rbx-wt-relay", flag.ContinueOnError)

	suffixesRaw := strings.Join(cfg.AllowedHostSuffixes, ",")
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP/HTTPS listen address (env: LISTEN_ADDR)")
	fs.StringVar(&cfg.TLSCertFile, "tls-cert", cfg.TLSCertFile, "TLS certificate file path (env: TLS_CERT_FILE)")
	fs.StringVar(&cfg.TLSKeyFile, "tls-key", cfg.TLSKeyFile, "TLS private key file path (env: TLS_KEY_FILE)")
	fs.StringVar(&cfg.AuthToken, "token", cfg.AuthToken, "Optional shared auth token (env: RELAY_AUTH_TOKEN)")
	fs.StringVar(&suffixesRaw, "allowed-hosts", suffixesRaw, "Comma-separated allowed host suffixes (env: ALLOWED_HOST_SUFFIXES)")
	fs.BoolVar(&cfg.AllowPrivateIPs, "allow-private-ips", cfg.AllowPrivateIPs, "Allow private/loopback upstream IPs for testing (env: ALLOW_PRIVATE_IPS)")
	fs.BoolVar(&cfg.SkipUpstreamCertVerify, "skip-upstream-cert-verify", cfg.SkipUpstreamCertVerify, "Skip upstream TLS certificate verification when no hashes provided (env: SKIP_UPSTREAM_CERT_VERIFY)")
	fs.IntVar(&cfg.MaxSessions, "max-sessions", cfg.MaxSessions, "Maximum concurrent WebTransport sessions (env: MAX_SESSIONS)")
	fs.IntVar(&cfg.MaxStreamsPerSession, "max-streams", cfg.MaxStreamsPerSession, "Maximum concurrent streams per session (env: MAX_STREAMS_PER_SESSION)")
	fs.DurationVar(&cfg.DialTimeout, "dial-timeout", cfg.DialTimeout, "Upstream QUIC/HTTP3 dial timeout (env: DIAL_TIMEOUT)")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", cfg.IdleTimeout, "Idle session timeout (env: IDLE_TIMEOUT)")
	fs.StringVar(&cfg.PublicURL, "public-url", cfg.PublicURL, "Optional public URL shown on status page (env: RELAY_PUBLIC_URL)")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	cfg.AllowedHostSuffixes = parseSuffixes(suffixesRaw)
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 64
	}
	if cfg.MaxStreamsPerSession <= 0 {
		cfg.MaxStreamsPerSession = 1024
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 15 * time.Second
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 2 * time.Minute
	}
	return cfg, nil
}

func parseSuffixes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		out := make([]string, len(DefaultAllowedHostSuffixes))
		copy(out, DefaultAllowedHostSuffixes)
		return out
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = make([]string, len(DefaultAllowedHostSuffixes))
		copy(out, DefaultAllowedHostSuffixes)
	}
	return out
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
