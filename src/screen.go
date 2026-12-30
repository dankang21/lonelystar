package main

import (
	"encoding/json"
	"time"
)

// Chromium sends a JPEG whenever the page changes (Page.startScreencast), and the window
// takes it with poll. The next picture is made only after the last one was taken, so that
// nothing piles up on a slow NAS or network.

func clampSize(w, h int) (int, int) {
	return min(max(w, 200), 3840), min(max(h, 150), 2400)
}

func (b *browser) resize(w, h int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, h = clampSize(w, h)
	if w == b.w && h == b.h {
		return
	}
	b.w, b.h = w, h
	if b.cur != nil {
		b.sendSize(b.cur)
		b.cast(false) // a new size alone does not always lead to a new picture
		b.cast(true)
	}
}

// touch wakes waiting polls although nothing has changed.
func (b *browser) touch() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bump()
}

// poll returns as soon as there is a newer picture than f or a newer state than s, or after
// wait. frame is nil without a new picture, and state is nil if Chromium has exited.
func (b *browser) poll(f, s int64, wait time.Duration) (state, frame []byte) {
	timeout := time.After(wait)
	b.mu.Lock()
	defer b.mu.Unlock()
	for waiting := true; waiting && b.frameSeq <= f && b.stateSeq <= s; {
		changed := b.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-timeout:
			waiting = false
		case <-b.done:
			b.mu.Lock()
			return nil, nil
		}
		b.mu.Lock()
	}
	if b.frameSeq > f {
		frame = b.frame
		b.taken()
	}
	cur := ""
	if b.cur != nil {
		cur = b.cur.ID
	}
	state, _ = json.Marshal(obj{"f": b.frameSeq, "s": b.stateSeq, "tabs": b.tabs, "cur": cur,
		"cursor": b.cursor, "note": b.note, "noteN": b.noteSeq})
	return state, frame
}

// ---- The functions from here on are called with b.mu held ----

func (b *browser) sendSize(t *tab) {
	b.send(t.sid, "Emulation.setDeviceMetricsOverride", obj{
		"width": b.w, "height": b.h, "deviceScaleFactor": 0, "mobile": false})
}

// cast turns the pictures of the current tab on or off. Turning them on always yields one
// picture, even if nothing has changed.
func (b *browser) cast(on bool) {
	if b.cur == nil || b.casting == on {
		return
	}
	t := b.cur
	b.casting, b.ack = on, nil
	if !on {
		b.send(t.sid, "Page.stopScreencast", nil)
		return
	}
	// With maxFramesInFlight 1, Chromium waits for an acknowledgement before it sends the next
	// picture. If the page has changed in the meantime, the latest picture follows at once
	// (sendLastFrame), so the final state is never missed.
	reply := b.start(t.sid, "Page.startScreencast", obj{
		"maxFramesInFlight": 1, "sendLastFrame": true, "quality": 80, "format": "jpeg"})
	go func() {
		if reply(nil, 10*time.Second) == nil || !b.alive() {
			return
		}
		// Chromium refuses this while it switches to another page. Try again in a moment.
		time.Sleep(100 * time.Millisecond)
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.cur == t && b.casting {
			b.cast(false)
			b.cast(true)
		}
	}()
}

// newFrame offers a new picture to the window.
func (b *browser) newFrame(frame []byte, ack json.RawMessage) {
	b.frame, b.ack = frame, ack
	b.frameSeq++
	b.wake()
	seq := b.frameSeq
	time.AfterFunc(250*time.Millisecond, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.frameSeq == seq && b.ack != nil {
			b.cast(false) // nobody is watching; taken turns it on again
		}
	})
}

// taken gets the next picture under way after the window has taken one.
func (b *browser) taken() {
	now := time.Now()
	// Pages that keep moving without input (ads, videos) are limited to about 7 pictures per
	// second. While the cast is on, Chromium renders 60 per second no matter how many are
	// taken, which keeps two or three cores of the NAS busy. So turn it off in between.
	moving := now.Sub(b.takenAt) < 400*time.Millisecond && now.Sub(b.inputAt) > time.Second
	b.takenAt = now
	switch {
	case !b.casting:
		b.cast(true)
	case b.ack == nil: // already acknowledged
	case moving:
		b.cast(false)
		time.AfterFunc(100*time.Millisecond, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.cast(true)
		})
	default:
		b.send(b.cur.sid, "Page.screencastFrameAck", obj{"sessionId": b.ack})
		b.ack = nil
	}
}
