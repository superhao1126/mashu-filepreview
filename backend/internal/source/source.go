// Package source downloads HTTP(S) and FTP files without forwarding preview credentials.
package source

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalidURL = errors.New("invalid source URL")
	ErrForbidden  = errors.New("source host is not allowed")
)

// NormalizeHost accepts exact DNS names or IP addresses, without ports or paths.
func NormalizeHost(value string) (string, error) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		return ip.Unmap().String(), nil
	}
	if len(host) == 0 || len(host) > 253 {
		return "", ErrInvalidURL
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrInvalidURL
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", ErrInvalidURL
			}
		}
	}
	return host, nil
}

func ParseURL(raw string) (*url.URL, error) {
	if len(raw) == 0 || len(raw) > 16<<10 || !utf8.ValidString(raw) || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ftp") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return nil, ErrInvalidURL
	}
	if _, err := NormalizeHost(u.Hostname()); err != nil {
		return nil, ErrInvalidURL
	}
	if port := u.Port(); port != "" {
		if _, err := net.LookupPort("tcp", port); err != nil || port == "0" {
			return nil, ErrInvalidURL
		}
	}
	return u, nil
}

type Client struct {
	http    *http.Client
	allowed map[string]bool
	timeout time.Duration
}

func New(hosts []string, timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	c := &Client{allowed: make(map[string]bool, len(hosts)), timeout: timeout}
	for _, value := range hosts {
		host, err := NormalizeHost(value)
		if err != nil {
			return nil, err
		}
		c.allowed[host] = true
	}
	c.http = &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			// Dial the validated IP directly; never resolve it again or use an environment proxy.
			DialContext: c.dialContext, DisableKeepAlives: true,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: timeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many source redirects")
			}
			req.Header.Del("Referer")
			if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
				req.Header.Del("Authorization")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return ErrInvalidURL
			}
			return c.checkURL(req.URL)
		},
	}
	return c, nil
}

func (c *Client) checkURL(u *url.URL) error {
	if _, err := ParseURL(u.String()); err != nil {
		return err
	}
	host, _ := NormalizeHost(u.Hostname())
	if len(c.allowed) > 0 && !c.allowed[host] {
		return ErrForbidden
	}
	return nil
}

func allowedIP(ip netip.Addr, trusted bool) bool {
	ip = ip.Unmap()
	// Even trusted hosts cannot target link-local metadata, multicast or unspecified addresses.
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if trusted {
		return ip.IsGlobalUnicast() || ip.IsLoopback()
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func (c *Client) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	normalized, err := NormalizeHost(host)
	if err != nil {
		return nil, err
	}
	if len(c.allowed) > 0 && !c.allowed[normalized] {
		return nil, ErrForbidden
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !allowedIP(ip, c.allowed[normalized]) {
			return nil, ErrForbidden
		}
	}
	var lastErr error
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("source host has no addresses")
	}
	return nil, lastErr
}

func (c *Client) Get(ctx context.Context, u *url.URL) (*http.Response, error) {
	if err := c.checkURL(u); err != nil {
		return nil, err
	}
	if u.Scheme == "ftp" {
		return c.getFTP(ctx, u)
	}
	clean := *u
	params := clean.Query()
	user, password := params.Get("basic.name"), params.Get("basic.pass")
	if user != "" || password != "" {
		params.Del("basic.name")
		params.Del("basic.pass")
		clean.RawQuery = params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clean.String(), nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", "file-preview")
	if user != "" || password != "" {
		req.SetBasicAuth(user, password)
	}
	return c.http.Do(req)
}
