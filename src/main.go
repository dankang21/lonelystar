// LonelyStar shows Chromium in a window on the Synology DSM desktop.
//
// One executable is installed under two names, and the name decides what it does:
//
//	lonelystar  the daemon, which runs and controls Chromium
//	ui/api.cgi  the CGI program run by DSM's web server; it hands each request to the daemon
//
// The two talk over a unix socket that only the package user can open. No TCP port is
// opened. Only the Go standard library is used.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

const (
	pkgDir   = "/var/packages/LonelyStar"
	chromium = pkgDir + "/target/chromium"
	varDir   = pkgDir + "/var"
	runDir   = varDir + "/run"
	sockPath = runDir + "/api.sock"

	maxBody = 4 << 20 // largest request body
)

func main() {
	// Do not look at the arguments: those of a CGI program can contain parts of the URL.
	if exe, err := os.Executable(); err == nil && filepath.Base(exe) == "lonelystar" {
		listen()
	} else {
		relay()
	}
}

// relay sends the environment, which describes the request, and then the body to the daemon.
func relay() {
	// DSM does not close stdin, so read exactly CONTENT_LENGTH bytes.
	size, _ := strconv.ParseInt(os.Getenv("CONTENT_LENGTH"), 10, 64)
	body := io.LimitReader(os.Stdin, size)
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		io.Copy(io.Discard, body)
		replyError(os.Stdout, "stopped", err.Error())
		return
	}
	defer conn.Close()
	json.NewEncoder(conn).Encode(os.Environ())
	io.Copy(conn, body) // ends early if the daemon refuses the request
	// The web server drops the connection if part of the body is left unread.
	io.Copy(io.Discard, body)
	io.Copy(os.Stdout, conn)
}

// reply writes a CGI response. DSM's nginx replaces the body of error statuses (403, 404,
// 5xx) with its own error page, so the status is always 200 and the body describes errors.
func reply(w io.Writer, contentType string, body ...[]byte) {
	size := 0
	for _, b := range body {
		size += len(b)
	}
	fmt.Fprintf(w, "Status: 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\n"+
		"Cache-Control: no-store\r\nX-Content-Type-Options: nosniff\r\n\r\n", contentType, size)
	for _, b := range body {
		w.Write(b)
	}
}

func replyJSON(w io.Writer, v any) {
	b, _ := json.Marshal(v)
	reply(w, "application/json", b)
}

// replyError sends a code, which the window turns into a message, and a detail that helps
// to find the cause.
func replyError(w io.Writer, code, detail string) {
	replyJSON(w, map[string]string{"error": code, "detail": detail})
}
