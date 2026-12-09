// Package system holds the engine's real outside world: running commands
// and checking apps over HTTP. Tests use fakes instead.
package system

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Exec runs commands with os/exec.
type Exec struct{}

// Run runs name with args and returns its combined output.
func (Exec) Run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// Output runs name with args and returns what it printed on stdout; its
// stderr is never read as output.
func (Exec) Output(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}

// HTTP checks apps over HTTP: on their own port, and through Caddy.
type HTTP struct {
	CaddyAddr string         // where Caddy listens for HTTPS: 127.0.0.1:443
	RootCAs   *x509.CertPool // nil: the system's (tests pass their own)
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// browserUA is what the address check sends, so Tinyauth answers it as it
// answers a visitor (a redirect to its login page).
const browserUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36 aurora-store"

// Health checks http://127.0.0.1:<port><path> answers 200.
func (h HTTP) Health(ctx context.Context, port int, path string) error {
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// HealthAt checks http://<addr><path> answers 200: an update's probe of an app
// on the address Docker publishes its port at (the arrs and SABnzbd publish on
// ADMIN_BIND, not 127.0.0.1). addr is host:port, from docker inspect.
func (h HTTP) HealthAt(ctx context.Context, addr, path string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil {
		return fmt.Errorf("%q isn't an address and port", addr)
	}
	if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("%q isn't an address and port", addr)
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("%q isn't a path", path)
	}
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// The engine asks for HealthAt, PlexVersion, Caddy's routes and a published
// front page through these interfaces.
var (
	_ engine.AddrProber    = HTTP{}
	_ engine.VersionProber = HTTP{}
	_ engine.RouteProber   = HTTP{}
	_ engine.FrontProber   = HTTP{}
)

// PlexVersion asks Plex's /identity on addr which version it runs: the
// version attribute of its MediaContainer, nothing else of the answer.
func (h HTTP) PlexVersion(ctx context.Context, addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil {
		return "", fmt.Errorf("%q isn't an address and port", addr)
	}
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/identity", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("answered %d", resp.StatusCode)
	}
	var mc struct {
		XMLName xml.Name
		Version string `xml:"version,attr"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&mc); err != nil || mc.XMLName.Local != "MediaContainer" {
		return "", errors.New("its answer isn't Plex's identity")
	}
	return mc.Version, nil
}

// FrontPage checks http://127.0.0.1:<port>/ answers as a draft's app's
// front page may (frontPageOK); a redirect isn't followed.
func (h HTTP) FrontPage(ctx context.Context, port int) error {
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if !frontPageOK(resp.StatusCode) {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// FrontPageAt is FrontPage on addr (host:port, from docker inspect): an
// update's probe of wg-easy's web port.
func (h HTTP) FrontPageAt(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil {
		return fmt.Errorf("%q isn't an address and port", addr)
	}
	if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
		return fmt.Errorf("%q isn't an address and port", addr)
	}
	c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if !frontPageOK(resp.StatusCode) {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// frontPageOK says whether a front page's status shows the app is up: 2xx,
// 3xx, 401 or 403 (D9). A 400 (an HTTPS-only port), a 404, a 5xx fail.
func frontPageOK(code int) bool {
	return (code >= 200 && code < 400) || code == http.StatusUnauthorized || code == http.StatusForbidden
}

// Key checks http://127.0.0.1:<port><path> answers 200 to a request with
// "Authorization: Bearer <key>" (and "Accept: application/json", which
// Laravel apps want of an API client). A 401 or 403 is an
// *engine.KeyRefused, so the engine stops waiting. The key goes in that
// header only; no error carries it, nor anything the app answered.
func (h HTTP) Key(ctx context.Context, port int, path, key string) error {
	c := &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return errors.New("no answer from the app")
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return &engine.KeyRefused{Status: resp.StatusCode}
	}
	return fmt.Errorf("answered %d", resp.StatusCode)
}

// Address asks Caddy for https://<host>/ as a browser would (Tinyauth tells
// browsers from API clients by their User-Agent), with the real certificate
// checked. It must be answered by Tinyauth: a redirect to its login page
// that names this address to come back to, or a 401 carrying Tinyauth's
// X-Tinyauth-Location header; never by the app. When public, the health path must reach the app (200)
// without a login.
func (h HTTP) Address(ctx context.Context, host, healthPath string, public bool) error {
	c, done := h.viaCaddy(host)
	defer done()
	if _, err := guarded(ctx, c, host, "/"); err != nil {
		return err
	}
	if !public {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+healthPath, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("its health check through Caddy answered %d", resp.StatusCode)
	}
	return nil
}

// viaCaddy is a client that dials Caddy on the host (CaddyAddr) for host's
// https:// addresses, with host's real certificate checked; done closes its
// connections.
func (h HTTP) viaCaddy(host string) (*http.Client, func()) {
	addr := h.CaddyAddr
	if addr == "" {
		addr = "127.0.0.1:443"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr) // the name stays the app's; only the dial is local
		},
		TLSClientConfig:   &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: h.RootCAs},
		ForceAttemptHTTP2: true,
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: tr, CheckRedirect: noRedirect}, tr.CloseIdleConnections
}

// guarded asks https://<host><path> as a browser would (Tinyauth tells
// browsers from API clients by their User-Agent and Accept), and it must be
// answered by Tinyauth: a redirect to its login page that names this address
// to come back to, or a 401 carrying Tinyauth's X-Tinyauth-Location header.
func guarded(ctx context.Context, c *http.Client, host, path string) (answered bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", browserUA)
	resp, err := c.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		if resp.Header.Get("X-Tinyauth-Location") == "" {
			return true, fmt.Errorf("answered 401, but not as Tinyauth does (no X-Tinyauth-Location)")
		}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// Tinyauth sends a visitor to its login page, naming where to come
		// back to: <its address>/login?redirect_uri=https://<host>/...
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || loc.Path != "/login" || !strings.HasPrefix(loc.Query().Get("redirect_uri"), "https://"+host+"/") {
			return true, fmt.Errorf("redirected somewhere other than the Tinyauth login for this address (%d)", resp.StatusCode)
		}
	default:
		return true, fmt.Errorf("answered %d without asking for the Tinyauth login", resp.StatusCode)
	}
	return true, nil
}

// Answers asks Caddy on the host for https://<host><path> (container updates
// 1.3: Caddy's probe, the Store tile's route) and takes any HTTP answer: the
// page's own, its fixed 503 included, or Caddy's own 502 while the page's
// socket is down. Only no answer (or a certificate that isn't host's) fails.
func (h HTTP) Answers(ctx context.Context, host, path string) error {
	c, done := h.viaCaddy(host)
	defer done()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Guarded asks Caddy on the host for https://<host><path>, as sent, as a
// browser would, and takes only Tinyauth's answer for this address
// (container updates 1.3: the guard checks).
func (h HTTP) Guarded(ctx context.Context, host, path string) error {
	c, done := h.viaCaddy(host)
	defer done()
	answered, err := guarded(ctx, c, host, path)
	if !answered {
		return fmt.Errorf("%w: %v", engine.ErrGuardUnavailable, err)
	}
	return err
}
