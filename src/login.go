package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	loginTTL = 30 * time.Second // how long the result of a login check is reused

	authenticateCGI = "/usr/syno/synoman/webman/modules/authenticate.cgi"
)

// logins checks that a request comes from an administrator who is logged in to DSM, and
// remembers the result for a short time.
type logins struct {
	mu    sync.Mutex
	known map[[32]byte]login // by hash of cookie, token and client address
}

type login struct {
	user  string
	until time.Time
}

// check runs for every request. If access is denied, code says why. After a logout from
// DSM, access ends within loginTTL, when the remembered result expires.
func (l *logins) check(env map[string]string, rawEnv []string) (name, code, detail string) {
	// Other sites cannot add this header (CORS), which prevents CSRF.
	if env["HTTP_X_LONELYSTAR"] != "1" || env["HTTP_COOKIE"] == "" {
		return "", "login", "no header or cookie"
	}
	token := env["HTTP_X_SYNO_TOKEN"]
	key := sha256.Sum256([]byte(env["HTTP_COOKIE"] + "\x00" + token + "\x00" + env["REMOTE_ADDR"]))
	l.mu.Lock()
	k, ok := l.known[key]
	l.mu.Unlock()
	if ok && time.Now().Before(k.until) {
		return k.user, "", ""
	}

	name, err := authenticate(token, rawEnv)
	if err != nil {
		return "", "login", err.Error()
	}
	if !isAdmin(name) {
		return "", "admin", ""
	}

	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.known == nil {
		l.known = map[[32]byte]login{}
	}
	for key, k := range l.known {
		if now.After(k.until) {
			delete(l.known, key)
		}
	}
	l.known[key] = login{name, now.Add(loginTTL)}
	return name, "", ""
}

// authenticate does what Synology's documentation describes: it passes the environment of
// the CGI program on to authenticate.cgi, which prints the name of the logged-in user. Exit
// code 5 means that there is no session, 7 that the token does not match.
func authenticate(token string, env []string) (string, error) {
	// The token from the DSM page may already be URL-encoded.
	if t, err := url.PathUnescape(token); err == nil {
		token = t
	}
	limit, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(limit, authenticateCGI)
	cmd.Env = append(env, "REQUEST_METHOD=GET", "CONTENT_LENGTH=0", "QUERY_STRING=SynoToken="+url.QueryEscape(token))
	out, err := cmd.Output()
	name := strings.TrimSpace(string(out))
	if err == nil && (name == "" || strings.ContainsAny(name, "\r\n")) {
		err = errors.New("authenticate.cgi: no user name")
	}
	return name, err
}

// isAdmin compares group numbers instead of names. Names can contain spaces, so a domain
// group such as "some administrators" could be mistaken for the real one.
func isAdmin(name string) bool {
	admins, err := user.LookupGroup("administrators")
	if err != nil {
		return false
	}
	out, err := exec.Command("/usr/bin/id", "-G", "--", name).Output()
	return err == nil && slices.Contains(strings.Fields(string(out)), admins.Gid)
}
