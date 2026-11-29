package render

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// A fake password for the tests, obviously not a real one.
const fakeLoginPassword = "fake-password-for-tests"

// dozzleUser is a user as Dozzle's users file gives it.
type dozzleUser struct {
	Name, Email, Password, Filter, Roles string
}

// readDozzleUsers reads a users file the way Dozzle's simple auth does
// (internal/auth/users.go, read in its source for step 3.2; reimplemented
// for the shape the Store writes, not for YAML at large): a top-level
// "users" map of user names to email, name, password, filter and roles. A
// password must be a 60-character bcrypt hash (a 64-character sha256 one is
// refused, as is any other length); each user needs a password, github or
// email; a missing name is the user name; blank roles are "all".
func readDozzleUsers(t *testing.T, file string) map[string]dozzleUser {
	t.Helper()
	users := map[string]dozzleUser{}
	in, cur := false, ""
	for n, l := range strings.Split(file, "\n") {
		if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok {
			t.Fatalf("line %d isn't a key: %q", n+1, l)
		}
		v = strings.TrimSpace(v)
		switch indent {
		case 0:
			in = k == "users" && v == ""
			if !in {
				t.Fatalf("line %d: a top-level key other than users: %q", n+1, k)
			}
		case 2:
			if !in || v != "" {
				t.Fatalf("line %d: a user that isn't a map under users", n+1)
			}
			if _, dup := users[k]; dup {
				t.Fatalf("user %s twice", k)
			}
			cur = k
			users[cur] = dozzleUser{}
		case 4:
			if cur == "" {
				t.Fatalf("line %d: a field outside a user", n+1)
			}
			u := users[cur]
			switch k {
			case "name":
				u.Name = v
			case "email":
				u.Email = v
			case "password":
				u.Password = v
			case "filter":
				u.Filter = v
			case "roles":
				u.Roles = v
			default:
				t.Fatalf("line %d: field %q Dozzle doesn't read", n+1, k)
			}
			users[cur] = u
		default:
			t.Fatalf("line %d: indent %d", n+1, indent)
		}
	}
	for name, u := range users {
		switch {
		case len(u.Password) == 64:
			t.Fatalf("user %s has a sha256 password hash, which is no longer supported", name)
		case u.Password != "" && len(u.Password) != 60:
			t.Fatalf("user %s: expected 60 characters, got %d", name, len(u.Password))
		case u.Password == "" && u.Email == "":
			t.Fatalf("user %s has no password, github, or email", name)
		}
		if u.Name == "" {
			u.Name = name
		}
		if strings.TrimSpace(u.Roles) == "" {
			u.Roles = "all"
		}
		users[name] = u
	}
	return users
}

// Dozzle's login file, as the engine writes it: one user, admin, whose
// password, as Dozzle checks it (bcrypt), is the one typed; nothing else of
// the password is in it.
func TestUsersFileIsDozzlesForm(t *testing.T) {
	a, _ := catalog.Get("dozzle")
	hash, err := bcrypt.GenerateFromPassword([]byte(fakeLoginPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	file, err := UsersFile(a, string(hash))
	if err != nil {
		t.Fatal(err)
	}
	users := readDozzleUsers(t, file)
	u, ok := users["admin"]
	if len(users) != 1 || !ok || u.Name != "Admin" || u.Email != "" || u.Roles != "all" || u.Filter != "" {
		t.Fatalf("users %+v", users)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(fakeLoginPassword)) != nil {
		t.Error("Dozzle wouldn't take the password typed")
	}
	if bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(fakeLoginPassword+"x")) == nil {
		t.Error("Dozzle would take another password")
	}
	if strings.Contains(file, fakeLoginPassword) || strings.Count(file, string(hash)) != 1 {
		t.Errorf("the file holds the password, or not the hash once:\n%s", file)
	}
	want := fmt.Sprintf("# Dozzle's login, written by the Store (aurora-store) at install; kept when it's removed.\nusers:\n  admin:\n    name: Admin\n    password: %s\n", hash)
	if file != want {
		t.Errorf("got\n%s\nwant\n%s", file, want)
	}
}

// UsersFile writes nothing but a bcrypt hash, for a users-file login only.
func TestUsersFileRefusesWhatIsntOne(t *testing.T) {
	a, _ := catalog.Get("dozzle")
	hash, _ := bcrypt.GenerateFromPassword([]byte(fakeLoginPassword), bcrypt.MinCost)
	for name, h := range map[string]string{
		"the password itself":   fakeLoginPassword,
		"empty":                 "",
		"a sha256":              strings.Repeat("ab", 32),
		"a hash with a newline": string(hash[:59]) + "\n",
		"a hash and more":       string(hash) + "\nroles: all",
		"an unknown version":    "$2x$" + string(hash[4:]),
	} {
		if _, err := UsersFile(a, h); err == nil || strings.Contains(err.Error(), fakeLoginPassword) {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, _ := catalog.Get("bazarr")
	s, _ := catalog.Get("speedtest-tracker")
	for _, x := range []catalog.App{b, s} {
		if _, err := UsersFile(x, string(hash)); err == nil {
			t.Errorf("%s has no users-file login", x.ID)
		}
	}
}

// A users-file login never puts a password's variable or file in the
// compose file, first start or not.
func TestUsersFileLoginsComposeHasNoPassword(t *testing.T) {
	a, _ := catalog.Get("dozzle")
	first, plain := ComposeParts(a, a.Defaults(), st, Parts{First: true}), ComposeParts(a, a.Defaults(), st, Parts{})
	if first != plain || strings.Contains(first, "FILE__") || strings.Contains(first, SecretsDir) || strings.Contains(first, "users.yml") {
		t.Errorf("the first start's compose file:\n%s", first)
	}
}
