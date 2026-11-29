package page

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Settings are the page's settings: a root-only file on the server
// (/etc/aurora-store-page/settings, written by install.sh) that systemd hands
// the page through LoadCredential. One "key=value" per line; # starts a
// comment:
//
//	domain=example.org            the stack's DOMAIN: the page is store.<domain>
//	dashboard=dash.example.org    the dashboard's address, for its link (optional)
//	allow=<tinyauth name>         who may use the page; one per line, or commas
//	token_key=<64+ hex digits>    the forms' key (random, from install.sh)
//
// Nothing in the file is ever printed or logged: errors name the line, not
// its value.
type Settings struct {
	Domain    string
	Dashboard string // host; "" for no link
	Allow     []string
	TokenKey  []byte
}

var hostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Origin is the page's own origin, the only one its forms are taken from.
func (s Settings) Origin() string { return "https://store." + s.Domain }

// Allowed says whether name may use the page.
func (s Settings) Allowed(name string) bool {
	for _, a := range s.Allow {
		if a == name {
			return true
		}
	}
	return false
}

// LoadSettings reads the settings file.
func LoadSettings(path string) (Settings, error) {
	f, err := os.Open(path)
	if err != nil {
		return Settings{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Settings{}, err
	}
	if !fi.Mode().IsRegular() {
		return Settings{}, fmt.Errorf("%s isn't a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return Settings{}, err
	}
	s, err := ParseSettings(b)
	if err != nil {
		return Settings{}, fmt.Errorf("%s: %v", path, err)
	}
	return s, nil
}

// ParseSettings reads settings from the file's bytes.
func ParseSettings(b []byte) (Settings, error) {
	var s Settings
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok {
			return Settings{}, fmt.Errorf("line %d isn't key=value", n)
		}
		if key != "allow" && seen[key] {
			return Settings{}, fmt.Errorf("line %d: %s is set twice", n, key)
		}
		seen[key] = true
		switch key {
		case "domain":
			if !hostRE.MatchString(val) {
				return Settings{}, fmt.Errorf("line %d: domain isn't a plain domain name", n)
			}
			s.Domain = val
		case "dashboard":
			if val != "" && !hostRE.MatchString(val) {
				return Settings{}, fmt.Errorf("line %d: dashboard isn't a plain host name", n)
			}
			s.Dashboard = val
		case "allow":
			for _, name := range strings.Split(val, ",") {
				name = strings.TrimSpace(name)
				if !engine.ValidName(name) {
					return Settings{}, fmt.Errorf("line %d: an allowed name must be 1 to 64 letters, digits and ._@-", n)
				}
				if !s.Allowed(name) {
					s.Allow = append(s.Allow, name)
				}
			}
		case "token_key":
			k, err := hex.DecodeString(val)
			if err != nil || len(k) < 32 {
				return Settings{}, fmt.Errorf("line %d: token_key must be at least 64 hex digits", n)
			}
			s.TokenKey = k
		default:
			return Settings{}, fmt.Errorf("line %d: not a setting the page knows (domain, dashboard, allow, token_key)", n)
		}
	}
	if err := sc.Err(); err != nil {
		return Settings{}, err
	}
	if err := s.Check(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// Check says what's wrong with settings, however they were made.
func (s Settings) Check() error {
	switch {
	case !hostRE.MatchString(s.Domain):
		return errors.New("no domain, or not a plain domain name")
	case s.Dashboard != "" && !hostRE.MatchString(s.Dashboard):
		return errors.New("dashboard isn't a plain host name")
	case len(s.Allow) == 0:
		return errors.New("no allowed name: nobody could use the page")
	case len(s.TokenKey) < 32:
		return errors.New("no token_key, or shorter than 32 bytes")
	}
	for _, name := range s.Allow {
		if !engine.ValidName(name) {
			return errors.New("an allowed name must be 1 to 64 letters, digits and ._@-")
		}
	}
	return nil
}
