package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

// inputEvent is one event from the window. M is either a DevTools command listed in
// passThrough or a command that input handles itself, and P holds its parameters.
type inputEvent struct {
	M string
	P json.RawMessage
}

// commands that go to Chromium as they are
var passThrough = map[string]bool{
	"Input.dispatchMouseEvent": true,
	"Input.dispatchKeyEvent":   true,
	"Input.insertText":         true,
	"Input.imeSetComposition":  true,
	"Page.stopLoading":         true,
}

// input handles events in order. For the event "copy" it returns the selected text.
func (b *browser) input(events []inputEvent) (copied string) {
	b.mu.Lock()
	b.inputAt = time.Now()
	b.mu.Unlock()
	for _, e := range events {
		b.mu.Lock()
		t := b.cur
		b.mu.Unlock()
		if t == nil {
			break
		}
		if passThrough[e.M] {
			b.send(t.sid, e.M, e.P)
			if e.M == "Input.dispatchMouseEvent" {
				b.hover(e.P)
			}
			continue
		}
		var p struct {
			ID, URL, Text string
			W, H          int
			N             int64
			OK            bool
		}
		if len(e.P) > 0 && json.Unmarshal(e.P, &p) != nil {
			continue
		}
		switch e.M {
		case "nav":
			if isWeb(p.URL) {
				b.navigate(t, p.URL)
			}
		case "back":
			b.travel(t, -1)
		case "forward":
			b.travel(t, 1)
		case "reload":
			b.mu.Lock()
			b.dismiss(t)
			b.mu.Unlock()
			b.send(t.sid, "Page.reload", nil)
		case "new":
			b.open(newTab)
		case "close":
			b.send("", "Target.closeTarget", obj{"targetId": p.ID})
		case "tab":
			b.mu.Lock()
			if i := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.ID == p.ID }); i >= 0 {
				b.show(b.tabs[i])
			}
			b.mu.Unlock()
		case "size":
			b.resize(p.W, p.H)
		case "answer":
			b.answer(p.N, p.OK, p.Text)
		case "copy":
			b.eval(t, selectionJS, &copied)
		}
	}
	return copied
}

func (b *browser) navigate(t *tab, addr string) {
	b.mu.Lock()
	b.dismiss(t)
	// The user is trying again, so ask again about certificates that were refused.
	maps.DeleteFunc(b.certAllow, func(_ string, allow bool) bool { return !allow })
	b.mu.Unlock()
	<-t.ready // before that, the event with the new address would be missed
	reply := b.start(t.sid, "Page.navigate", obj{"url": addr})
	go func() {
		var r struct{ ErrorText string }
		err := reply(&r, 5*time.Minute)
		// ERR_ABORTED: stopped by the user, a download, or a refused certificate.
		if err != nil || r.ErrorText == "" || r.ErrorText == "net::ERR_ABORTED" {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		t.Err = r.ErrorText
		b.bump()
	}()
}

// travel goes back (-1) or forward (+1). It does not run history.back(), because the page
// could have replaced it.
func (b *browser) travel(t *tab, step int) {
	b.mu.Lock()
	b.dismiss(t)
	b.mu.Unlock()
	reply := b.start(t.sid, "Page.getNavigationHistory", nil)
	go func() {
		var h struct {
			CurrentIndex int
			Entries      []struct{ ID int }
		}
		if reply(&h, 5*time.Second) != nil {
			return
		}
		if i := h.CurrentIndex + step; i >= 0 && i < len(h.Entries) {
			b.send(t.sid, "Page.navigateToHistoryEntry", obj{"entryId": h.Entries[i].ID})
		}
	}()
}

// answer passes on the answer to dialog n. The number identifies the tab, because the user
// may have switched to another one in the meantime.
func (b *browser) answer(n int64, ok bool, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.tabs, func(t *tab) bool { return t.Dlg != nil && t.Dlg.N == n })
	if i < 0 {
		return
	}
	t := b.tabs[i]
	d := t.Dlg
	t.Dlg = nil
	if d.Type == "cert" {
		b.certAllow[d.From] = ok
	} else {
		b.closeDialog(t, ok, text)
	}
	b.settleCerts()
	b.bump()
}

func (b *browser) hover(event json.RawMessage) {
	var p struct{ X, Y float64 }
	if json.Unmarshal(event, &p) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mouseX, b.mouseY = p.X, p.Y
	if b.cur != nil {
		b.look(b.cur)
	}
}

// look asks the page in t for two things that no event reports: its title, and the cursor to
// show at the mouse position. The answer takes a while if the page is busy or shows a dialog,
// so a goroutine waits for it. While it waits, further calls lead to only one more question.
func (b *browser) look(t *tab) { // called with b.mu held
	t.stale = true
	if t.looking {
		return
	}
	t.looking = true
	go func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for t.stale {
			t.stale = false
			question := fmt.Sprintf(lookJS, b.mouseX, b.mouseY)
			b.mu.Unlock()
			var r struct{ T, C string }
			err := b.eval(t, question, &r)
			b.mu.Lock()
			if err != nil {
				continue
			}
			if t.Title != r.T {
				t.Title = r.T
				b.bump()
			}
			if t == b.cur && b.cursor != r.C {
				b.cursor = r.C
				b.bump()
			}
		}
		t.looking = false
	}()
}

// Of a cursor like "url(…), pointer", only the last word is used.
const lookJS = `(()=>{const e=document.elementFromPoint(%g,%g);let c=e?getComputedStyle(e).cursor.match(/[a-z-]*$/)[0]:'';` +
	`if(c=='auto'&&(/^(INPUT|TEXTAREA)$/.test(e.tagName)||e.isContentEditable))c='text';` +
	`return{t:document.title.slice(0,200),c}})()`

const selectionJS = `(()=>{const e=document.activeElement;` +
	`return e&&/^(INPUT|TEXTAREA)$/.test(e.tagName)&&e.selectionStart!=null` +
	`?e.value.slice(e.selectionStart,e.selectionEnd):String(getSelection())})()`

// ownWorld is where the JavaScript of this program runs. Like that of a browser extension, it
// sees the page but not the page's variables and functions, so the page cannot tamper with it.
const ownWorld = "lonelystar"

func (b *browser) eval(t *tab, expr string, out any) error {
	var world struct{ ExecutionContextID int }
	err := b.call(t.sid, "Page.createIsolatedWorld", obj{"frameId": t.ID, "worldName": ownWorld}, &world, time.Second)
	if err != nil {
		return err
	}
	var r struct {
		Result struct{ Value json.RawMessage }
	}
	err = b.call(t.sid, "Runtime.evaluate",
		obj{"expression": expr, "contextId": world.ExecutionContextID, "returnByValue": true}, &r, time.Second)
	if err != nil {
		return err
	}
	return json.Unmarshal(r.Result.Value, out)
}
