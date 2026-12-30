package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxTabs = 8
	newTab  = "data:," // address of a new tab; about:blank could also be a popup opened by a page
)

type tab struct {
	ID      string  `json:"id"`
	URL     string  `json:"url"`
	Title   string  `json:"title"`
	Loading bool    `json:"loading"`
	Err     string  `json:"err,omitempty"` // why the page could not be opened
	Dlg     *dialog `json:"dlg,omitempty"`

	sid   string        // DevTools session
	win   int           // window number inside Chromium
	next  string        // the address it is navigating to, if any
	ready chan struct{} // closed when the tab has started to report events

	stale, looking bool // see look
}

// dialog is a question to the user (alert, confirm, prompt, beforeunload, cert).
type dialog struct {
	N    int64  `json:"n"`
	Type string `json:"type"`
	From string `json:"from"`
	Msg  string `json:"msg"`
	Def  string `json:"def"`
}

// certError is a certificate error that waits for a decision.
type certError struct {
	t       *tab
	eventID int
	host    string
	kind    string
	page    string // the address the tab is navigating to, or "" for something inside the page
}

// onEvent receives Chromium's events in order. For a picture event, frame is the JPEG.
func (b *browser) onEvent(m message, frame []byte) {
	var p struct { // the values of all events handled below
		SessionID  json.RawMessage // a string or a number, depending on the event
		TargetInfo struct{ TargetID, Type, URL, OpenerID string }
		Frame      struct{ ID, ParentID, URL, URLFragment, UnreachableURL string }
		FrameID    string
		URL        string

		Type, Message, DefaultPrompt string
		EventID                      int
		ErrorType, RequestURL        string
		SuggestedFilename            string
		NavigationType               string
		UserGesture                  bool
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	switch m.Method {
	case "Target.attachedToTarget":
		var sid string
		json.Unmarshal(p.SessionID, &sid)
		if p.TargetInfo.Type == "iframe" {
			b.send(sid, "Page.enable", nil)
			b.prepare(sid)
			b.send(sid, "Runtime.runIfWaitingForDebugger", nil)
			return
		}
		if len(b.tabs) >= maxTabs {
			// Closing it while paused would also freeze its opener, which is in the same process.
			b.send(sid, "Runtime.runIfWaitingForDebugger", nil)
			b.send("", "Target.closeTarget", obj{"targetId": p.TargetInfo.TargetID})
			b.notify(fmt.Sprintf("Up to %d tabs can be open", maxTabs))
			return
		}
		t := &tab{ID: p.TargetInfo.TargetID, URL: address(p.TargetInfo.URL), sid: sid, ready: make(chan struct{})}
		// A tab opened by a page appears next to it. It is shown at once only if the user has
		// just clicked something there. Otherwise a page in the background, or an ad, could
		// open a tab that catches a password while it is being typed.
		opener := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.ID == p.TargetInfo.OpenerID })
		show := b.cur == nil
		if opener >= 0 && b.tabs[opener] == b.cur && time.Since(b.clicked) < 5*time.Second {
			show, b.clicked = true, time.Time{}
		}
		if opener < 0 {
			opener = len(b.tabs) - 1
		}
		b.tabs = slices.Insert(b.tabs, opener+1, t)
		b.setup(t)
		if show {
			b.show(t)
		}
		b.bump()
		return
	case "Page.windowOpen": // comes right before the new tab
		if p.UserGesture {
			b.clicked = time.Now()
		}
		return
	case "Target.detachedFromTarget":
		var sid string
		json.Unmarshal(p.SessionID, &sid)
		b.removeTab(sid)
		return
	case "Browser.downloadWillBegin":
		b.notify("Downloads are not supported: " + clip(p.SuggestedFilename))
		return
	}

	i := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.sid == m.SessionID })
	if i < 0 {
		return
	}
	t := b.tabs[i]
	switch m.Method {
	case "Page.screencastFrame":
		if t != b.cur || frame == nil {
			return
		}
		if bytes.Equal(frame, b.frame) { // restarting the cast repeats the last picture
			b.send(t.sid, "Page.screencastFrameAck", obj{"sessionId": p.SessionID})
			return
		}
		b.newFrame(frame, p.SessionID)
	case "Page.frameStartedNavigating":
		if p.FrameID == t.ID && !strings.HasSuffix(p.NavigationType, "ameDocument") { // not sameDocument or historySameDocument
			t.next = p.URL
			if t.Dlg != nil && t.Dlg.Type != "beforeunload" && t.Dlg.Type != "cert" {
				t.Dlg = nil // for the reason see javascriptDialogOpening
				b.closeDialog(t, false, "")
				b.bump()
			}
		}
	case "Page.frameNavigated":
		if p.Frame.ParentID != "" {
			return
		}
		t.next = ""
		t.URL = address(p.Frame.URL + p.Frame.URLFragment)
		if p.Frame.UnreachableURL != "" {
			t.URL = address(p.Frame.UnreachableURL)
			if t.Err == "" {
				t.Err = "The site cannot be reached"
			}
		} else {
			t.Err = ""
		}
		b.bump()
	case "Page.navigatedWithinDocument":
		if p.FrameID == t.ID {
			t.URL = address(p.URL)
			b.bump()
		}
	case "Page.frameStartedLoading":
		if p.FrameID == t.ID {
			t.Loading = true
			b.bump()
			b.look(t)
		}
	case "Page.frameStoppedLoading":
		if p.FrameID == t.ID {
			t.Loading, t.next = false, ""
			b.bump()
			b.look(t)
		}
	case "Page.domContentEventFired":
		b.look(t)
	case "Page.javascriptDialogOpening":
		if (t.next != "" || t != b.cur) && p.Type != "beforeunload" {
			// Answer it right away and show its text as a notice, for two reasons. Once the next
			// page arrives, Chromium no longer accepts an answer and the tab hangs. And a dialog
			// in the background would also block the current tab if both are from the same site.
			b.closeDialog(t, p.Type == "alert", "")
			b.notify("[" + speaker(p.URL, t.URL) + "] " + clip(p.Message))
			return
		}
		b.ask(t, p.Type, speaker(p.URL, t.URL), p.Message, p.DefaultPrompt)
	case "Page.javascriptDialogClosed":
		if t.Dlg != nil && t.Dlg.Type != "cert" {
			t.Dlg = nil
			b.settleCerts()
			b.bump()
		}
	case "Security.certificateError":
		b.certs = append(b.certs, certError{t, p.EventID, hostOf(p.RequestURL), p.ErrorType, t.next})
		b.settleCerts()
	case "Inspector.targetCrashed":
		t.Err = "The page crashed. The NAS may have run out of memory."
		t.Loading = false
		b.bump()
	}
}

// ---- The functions from here on are called with b.mu held ----

// Chromium draws the list of a <select> in a separate popup, which is missing from the
// picture. The standard CSS value base-select makes it part of the page. The text cursor
// stops blinking as well, which saves pictures.
const pageCSS = `select:not([multiple]):not([size]),select[size="1"],::picker(select){appearance:base-select!important}` +
	`::picker(select){max-height:60vh;overflow:auto}*{caret-animation:manual}`

// prepare sets up a tab or an iframe. An iframe from another site has a process and a
// session of its own. Both are paused until runIfWaitingForDebugger.
func (b *browser) prepare(sid string) {
	b.send(sid, "Target.setAutoAttach", obj{ // the iframes inside
		"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true,
		"filter": []obj{{"type": "iframe"}},
	})
	css, _ := json.Marshal(pageCSS)
	b.send(sid, "Page.addScriptToEvaluateOnNewDocument", obj{
		"worldName": ownWorld, "runImmediately": true,
		"source": `(()=>{const s=new CSSStyleSheet();s.replaceSync(` + string(css) + `);` +
			`document.adoptedStyleSheets=[...document.adoptedStyleSheets,s]})()`,
	})
	// With --user-agent alone, the client hints would still say "HeadlessChrome".
	b.send(sid, "Emulation.setUserAgentOverride", obj{
		"userAgent": userAgent(), "acceptLanguage": b.opt.Lang,
		"userAgentMetadata": obj{
			"brands":   []obj{{"brand": "Chromium", "version": chromiumMajor()}, {"brand": "Not:A-Brand", "version": "8"}},
			"platform": "Linux", "platformVersion": "", "architecture": "x86", "model": "", "mobile": false,
		},
	})
}

func (b *browser) setup(t *tab) {
	enabled := b.start(t.sid, "Page.enable", nil)
	go func() {
		enabled(nil, 10*time.Second)
		close(t.ready)
	}()
	b.prepare(t.sid)
	b.send(t.sid, "Inspector.enable", nil)
	b.send(t.sid, "Security.enable", nil)
	b.send(t.sid, "Security.setOverrideCertificateErrors", obj{"override": true})
	b.send(t.sid, "Emulation.setFocusEmulationEnabled", obj{"enabled": true})
	b.sendSize(t)
	b.send(t.sid, "Runtime.runIfWaitingForDebugger", nil)

	window := b.start("", "Browser.getWindowForTarget", obj{"targetId": t.ID})
	go func() {
		var r struct{ WindowID int }
		if window(&r, time.Minute) != nil {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		t.win = r.WindowID
		if b.cur != t {
			b.setVisible(t, false)
		}
	}()
}

// open creates a tab and shows it. Only tabs created here are always shown.
func (b *browser) open(addr string) {
	created := b.start("", "Target.createTarget", obj{"url": addr})
	go func() {
		var r struct{ TargetID string }
		if created(&r, time.Minute) != nil {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if i := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.ID == r.TargetID }); i >= 0 {
			b.show(b.tabs[i])
		}
	}()
}

// show makes t the current tab.
func (b *browser) show(t *tab) {
	if b.cur == t {
		return
	}
	if b.cur != nil {
		b.cast(false)
		b.setVisible(b.cur, false)
	}
	b.cur = t
	b.setVisible(t, true)
	b.sendSize(t)
	b.cast(true)
	b.bump()
}

// setVisible hides background tabs, as in any other browser. Otherwise Chromium considers
// every tab visible and keeps drawing things like animated ads in all of them.
func (b *browser) setVisible(t *tab, on bool) {
	if t.win == 0 {
		return // setup does this as soon as the number is known
	}
	state := "minimized"
	if on {
		state = "normal"
	}
	b.send("", "Browser.setWindowBounds", obj{"windowId": t.win, "bounds": obj{"windowState": state}})
	b.send(t.sid, "Emulation.setFocusEmulationEnabled", obj{"enabled": on})
}

func (b *browser) removeTab(sid string) {
	i := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.sid == sid })
	if i < 0 {
		return
	}
	t := b.tabs[i]
	b.tabs = slices.Delete(b.tabs, i, i+1)
	b.certs = slices.DeleteFunc(b.certs, func(c certError) bool { return c.t == t })
	if b.cur == t {
		b.cur, b.casting, b.ack = nil, false, nil
		if len(b.tabs) > 0 {
			b.show(b.tabs[max(i-1, 0)])
		} else {
			b.open(newTab)
		}
	}
	b.bump()
}

// bump tells the window that the state has changed.
func (b *browser) bump() {
	b.stateSeq++
	b.wake()
}

func (b *browser) wake() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// notify shows a notice in the window for a moment.
func (b *browser) notify(text string) {
	b.note = text
	b.noteSeq++
	b.bump()
}

func (b *browser) ask(t *tab, kind, from, msg, def string) {
	b.dlgSeq++
	t.Dlg = &dialog{b.dlgSeq, kind, from, clip(msg), clip(def)}
	b.bump()
}

func (b *browser) closeDialog(t *tab, ok bool, text string) {
	next := t.next
	reply := b.start(t.sid, "Page.handleJavaScriptDialog", obj{"accept": ok, "promptText": text})
	go func() {
		err := reply(nil, 5*time.Second)
		if err != nil && next != "" && strings.Contains(err.Error(), "active page") {
			// The answer came too late and the tab hangs. Continue in a new tab and close it.
			if !isWeb(next) {
				next = newTab
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.cur == t {
				b.open(next)
			} else {
				b.send("", "Target.createTarget", obj{"url": next})
			}
			b.send("", "Target.closeTarget", obj{"targetId": t.ID})
		}
	}()
}

// settleCerts applies the decisions the user has made and asks about hosts without one.
func (b *browser) settleCerts() {
	var rest []certError
	for _, c := range b.certs {
		allow, known := b.certAllow[c.host]
		if !known && c.host != "" {
			if c.t.Dlg == nil {
				b.ask(c.t, "cert", c.host, c.kind, "")
			}
			rest = append(rest, c)
			continue
		}
		action := "cancel"
		if allow {
			action = "continue"
		}
		b.send(c.t.sid, "Security.handleCertificateError", obj{"eventId": c.eventID, "action": action})
		if !allow && c.page != "" {
			c.t.URL, c.t.Err = address(c.page), "Not connected, because the certificate is not trusted"
			b.bump()
		}
	}
	b.certs = rest
}

// dismiss closes the dialog of t, because the user wants to go somewhere else.
func (b *browser) dismiss(t *tab) {
	b.certs = slices.DeleteFunc(b.certs, func(c certError) bool {
		if c.t == t {
			b.send(t.sid, "Security.handleCertificateError", obj{"eventId": c.eventID, "action": "cancel"})
		}
		return c.t == t
	})
	if t.Dlg == nil {
		return
	}
	if t.Dlg.Type != "cert" {
		b.closeDialog(t, false, "")
	}
	t.Dlg = nil
	b.bump()
}

// ---- Helpers ----

// clip limits the length of text from web pages, since the state goes along with every picture.
func clip(s string) string {
	if len(s) > 2000 {
		s = strings.ToValidUTF8(s[:2000], "") + "…"
	}
	return s
}

// split cuts a web address into scheme, host with port, and the rest. For anything else, the
// host is empty. Chromium accepts more than url.Parse, for example a path with a single %.
// The user name and password are left out: bank.com@evil.com would look like bank.com.
func split(addr string) (scheme, host, rest string) {
	scheme, rest, _ = strings.Cut(addr, "://")
	if !slices.Contains([]string{"http", "https", "ws", "wss"}, scheme) {
		return "", "", addr
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	host, rest = rest[:end], rest[end:]
	return scheme, host[strings.LastIndex(host, "@")+1:], rest
}

func hostOf(addr string) string {
	_, host, _ := split(strings.TrimPrefix(addr, "blob:"))
	return host
}

// address prepares the address of a page for the window. If it is longer than web servers
// accept, only the site remains, because opening part of an address leads somewhere else.
func address(addr string) string {
	scheme, host, rest := split(addr)
	if host == "" {
		return clip(addr)
	}
	if len(rest) > 8000 {
		rest = "/"
	}
	return scheme + "://" + clip(host) + rest
}

// speaker says where a dialog comes from. An embedded page, such as an ad, must not speak in
// the name of the page around it.
func speaker(frame, page string) string {
	from, around := clip(hostOf(frame)), clip(hostOf(page))
	switch {
	case from == "" && around == "":
		return "a blank page"
	case from == "":
		return "something embedded in " + around
	case from != around && around != "":
		return from + ", embedded in " + around
	}
	return from
}

// isWeb tells whether an address may be opened. Schemes such as file: and chrome: would give
// access to files on the NAS.
func isWeb(addr string) bool {
	addr = strings.ToLower(addr)
	return strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://")
}
