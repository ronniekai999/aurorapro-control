// Package stack reads what the Store needs to know about the media stack in
// /opt/mediastack: where things live and its public names. It reads only the
// .env keys it names, never the API keys and hashes the same file holds, and
// checks each value before it goes into a compose file or a Caddy route.
package stack

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Stack is the stack's layout and names.
type Stack struct {
	Dir      string // /opt/mediastack
	AppData  string // APPDATA: app settings and databases
	DataRoot string // DATA_ROOT: downloads and library
	Domain   string // DOMAIN
	PUID     string
	PGID     string
	TZ       string // STACK_TZ
	// Hosts are the stack's other public names (EMBY_HOST and the rest), so a
	// Store app can't take one.
	Hosts []string
}

// The .env keys this package reads; nothing else in the file is looked at.
var keys = []string{"APPDATA", "DATA_ROOT", "DOMAIN", "PUID", "PGID", "STACK_TZ",
	"EMBY_HOST", "PLEX_HOST", "DASH_HOST", "VPN_HOST"}

var (
	hostRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	idRE   = regexp.MustCompile(`^[0-9]{1,10}$`)
	tzRE   = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)
)

// Load reads dir/.env.
func Load(dir string) (Stack, error) {
	vals, err := readKeys(filepath.Join(dir, ".env"))
	if err != nil {
		return Stack{}, err
	}
	s := Stack{
		Dir:      dir,
		AppData:  vals["APPDATA"],
		DataRoot: vals["DATA_ROOT"],
		Domain:   vals["DOMAIN"],
		PUID:     vals["PUID"],
		PGID:     vals["PGID"],
		TZ:       vals["STACK_TZ"],
	}
	if s.AppData == "" {
		s.AppData = "/srv/appdata" // setup.sh's default
	}
	if s.DataRoot == "" {
		s.DataRoot = "/data"
	}
	for _, k := range []string{"EMBY_HOST", "PLEX_HOST", "DASH_HOST", "VPN_HOST"} {
		if h := vals[k]; h != "" {
			s.Hosts = append(s.Hosts, h)
		}
	}
	return s, s.check()
}

func (s Stack) check() error {
	var bad []string
	for name, p := range map[string]string{"APPDATA": s.AppData, "DATA_ROOT": s.DataRoot} {
		if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || strings.ContainsAny(p, " :\"'$\n\\`") {
			bad = append(bad, name+" must be a clean absolute path")
		}
	}
	if !hostRE.MatchString(s.Domain) {
		bad = append(bad, "DOMAIN must be a domain name")
	}
	if !idRE.MatchString(s.PUID) || !idRE.MatchString(s.PGID) {
		bad = append(bad, "PUID and PGID must be numbers")
	}
	if !tzRE.MatchString(s.TZ) {
		bad = append(bad, "STACK_TZ must be a time zone name")
	}
	for _, h := range s.Hosts {
		if !hostRE.MatchString(h) {
			bad = append(bad, "the *_HOST names must be host names")
			break
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s/.env: %s", s.Dir, strings.Join(bad, "; "))
	}
	return nil
}

// readKeys returns the values of the wanted keys, as setup.sh writes them
// (KEY=value, maybe quoted). Other lines are skipped without being kept.
func readKeys(file string) (map[string]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("reading the stack's settings: %w", err)
	}
	defer f.Close()
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || !want[k] {
			continue
		}
		if _, seen := out[k]; seen {
			continue // the first one wins, as setup.sh's env_get reads it
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading the stack's settings: %w", err)
	}
	return out, nil
}
