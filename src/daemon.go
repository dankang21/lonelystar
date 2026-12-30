package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	idleLimit = 5 * time.Minute  // how long Chromium keeps running once the window is closed
	pollWait  = 20 * time.Second // how long a poll is held open while nothing changes
)

// server lends a single Chromium to one window of one user at a time.
type server struct {
	logins logins

	mu   sync.Mutex
	br   *browser
	user string    // the DSM user who has the browser
	win  string    // the window that shows it; opening another one disconnects it
	seen time.Time // time of the last request
}

func listen() {
	syscall.Umask(0o077)
	signal.Ignore(syscall.SIGHUP)
	// DSM saves the memory of crashed programs on the volume, which would be hundreds of MB
	// for Chromium. It receives core dumps through a pipe, where Linux ignores a limit of 0
	// and only 1 turns them off (fs/coredump.c).
	syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 1, Max: 1})
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		log.Fatal(err)
	}
	os.Chmod(runDir, 0o700)
	os.Remove(sockPath)
	l, err := net.Listen("unix", sockPath)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{}
	go s.reapIdle()
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		<-stop
		l.Close()
		s.mu.Lock() // never unlocked, so that no browser starts during the shutdown
		s.stopBrowser()
		os.Exit(0)
	}()

	log.Printf("started (Chromium %s)", chromiumVersion())
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			select {} // the goroutine above ends the process
		}
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go s.serve(c)
	}
}

func (s *server) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(pollWait + 40*time.Second))
	in := json.NewDecoder(c)
	var vars []string
	if in.Decode(&vars) != nil {
		return
	}
	env := map[string]string{}
	for _, kv := range vars {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	// Only read the body after this check. Otherwise anyone could fill the memory.
	name, code, detail := s.logins.check(env, vars)
	if code != "" {
		replyError(c, code, detail)
		return
	}
	if size, _ := strconv.Atoi(env["CONTENT_LENGTH"]); size > maxBody {
		replyError(c, "large", "")
		return
	}
	q, _ := url.ParseQuery(env["QUERY_STRING"])
	win := q.Get("win")
	if win == "" {
		replyError(c, "win", "")
		return
	}

	switch q.Get("op") {
	case "open":
		var o options
		if in.Decode(&o) != nil {
			replyError(c, "json", "")
			return
		}
		fresh, err := s.open(name, win, o)
		if err != nil {
			log.Printf("cannot start Chromium: %v", err)
			replyError(c, "start", err.Error())
			return
		}
		replyJSON(c, map[string]any{"fresh": fresh, "chromium": chromiumVersion(), "built": buildDate()})

	case "poll":
		br, code := s.current(name, win)
		if br == nil {
			replyError(c, code, "")
			return
		}
		haveFrame, _ := strconv.ParseInt(q.Get("f"), 10, 64)
		haveState, _ := strconv.ParseInt(q.Get("s"), 10, 64)
		state, frame := br.poll(haveFrame, haveState, pollWait)
		if state == nil {
			replyError(c, "gone", "")
			return
		}
		// The state is one line of JSON, and the picture (JPEG) follows it.
		reply(c, "application/octet-stream", state, []byte("\n"), frame)

	case "input":
		br, code := s.current(name, win)
		if br == nil {
			replyError(c, code, "")
			return
		}
		var events []inputEvent
		if in.Decode(&events) != nil {
			replyError(c, "json", "")
			return
		}
		replyJSON(c, map[string]string{"copy": br.input(events)})

	case "reset": // the window sends "open" again after the reply
		if _, code := s.current(name, win); code == "taken" {
			replyError(c, code, "")
			return
		}
		if err := s.reset(name); err != nil {
			replyError(c, "reset", err.Error())
			return
		}
		replyJSON(c, map[string]bool{"ok": true})

	default:
		replyError(c, "op", "")
	}
}

// open makes win the current window and starts Chromium if necessary.
func (s *server) open(name, win string, o options) (fresh bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.clean()
	if s.br != nil && (s.user != name || s.br.opt.Scale != o.Scale || !s.br.alive()) {
		s.stopBrowser()
	}
	if s.br == nil {
		if s.br, err = startBrowser(profileDir(name), o); err != nil {
			s.br = nil
			return false, err
		}
		fresh = true
		log.Print("Chromium started")
	}
	s.user, s.win, s.seen = name, win, time.Now()
	s.br.resize(o.W, o.H)
	s.br.touch() // wake the previous window, so that it learns it was replaced
	return fresh, nil
}

// current returns the browser if this window may use it, or the reason why it may not.
func (s *server) current(name, win string) (br *browser, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.br == nil || !s.br.alive() {
		return nil, "gone"
	}
	if s.win != win || s.user != name {
		return nil, "taken"
	}
	s.seen = time.Now()
	return s.br, ""
}

// reset deletes all cookies, history and cached files.
func (s *server) reset(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopBrowser()
	return os.RemoveAll(profileDir(name))
}

func (s *server) stopBrowser() { // called with s.mu held
	if s.br != nil {
		s.br.stop()
		s.br = nil
		log.Print("Chromium stopped")
	}
}

func (s *server) reapIdle() {
	for {
		time.Sleep(30 * time.Second)
		s.mu.Lock()
		if s.br != nil && (!s.br.alive() || time.Since(s.seen) > idleLimit) {
			s.stopBrowser()
		}
		s.mu.Unlock()
	}
}

func profileDir(name string) string {
	id := sha256.Sum256([]byte(name))
	return filepath.Join(varDir, "profile", hex.EncodeToString(id[:8]))
}

// The build writes "version date" to chromium/VERSION.
func chromiumVersion() string { return versionField(0) }
func buildDate() string       { return versionField(1) }

func versionField(i int) string {
	b, _ := os.ReadFile(chromium + "/VERSION")
	if f := strings.Fields(string(b)); i < len(f) {
		return f[i]
	}
	return ""
}
