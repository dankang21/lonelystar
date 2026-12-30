package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sync"
	"time"
)

// devtools is the connection that controls Chromium (--remote-debugging-pipe). Instead of
// opening a debugging port, it exchanges messages over two pipes, as JSON ending in NUL.
type devtools struct {
	in   *os.File      // commands are written here
	done chan struct{} // closed when Chromium has exited

	sendMu  sync.Mutex
	nextID  int
	waiting map[int]chan message
}

type message struct {
	ID        int // the command this replies to, or 0 for an event
	Method    string
	SessionID string // every tab has its own session
	Params    json.RawMessage
	Result    json.RawMessage
	Error     *struct{ Message string }
}

type obj = map[string]any

// maxMessage is more than the largest picture needs. Only hostile pages cause longer messages,
// for example with a history full of very long addresses.
const maxMessage = 32 << 20

func (d *devtools) alive() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

// send does not wait for a reply. With an empty sid, the command is for the browser, not a tab.
func (d *devtools) send(sid, method string, params any) { d.write(sid, method, params, nil) }

// call waits for the reply and stores it in result.
func (d *devtools) call(sid, method string, params, result any, wait time.Duration) error {
	return d.start(sid, method, params)(result, wait)
}

// start sends a command at once and returns a function that waits for the reply. This keeps
// commands in order even if a goroutine does the waiting.
func (d *devtools) start(sid, method string, params any) func(result any, wait time.Duration) error {
	ch := make(chan message, 1)
	id := d.write(sid, method, params, ch)
	return func(result any, wait time.Duration) error {
		defer func() {
			d.sendMu.Lock()
			delete(d.waiting, id)
			d.sendMu.Unlock()
		}()
		select {
		case m := <-ch:
			if m.Error != nil {
				return errors.New(method + ": " + m.Error.Message)
			}
			if result == nil {
				return nil
			}
			return json.Unmarshal(m.Result, result)
		case <-d.done:
			return errors.New("Chromium has exited")
		case <-time.After(wait):
			return errors.New(method + ": no reply")
		}
	}
}

func (d *devtools) write(sid, method string, params any, ch chan message) int {
	d.sendMu.Lock()
	defer d.sendMu.Unlock()
	d.nextID++
	m := obj{"id": d.nextID, "method": method}
	if params != nil {
		m["params"] = params
	}
	if sid != "" {
		m["sessionId"] = sid
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return 0
	}
	if ch != nil {
		d.waiting[d.nextID] = ch
	}
	d.in.Write(append(raw, 0))
	return d.nextID
}

// readLoop hands replies to whoever is waiting for them, and events to onEvent.
func (d *devtools) readLoop(out *os.File, onEvent func(m message, frame []byte)) {
	defer out.Close()
	in := bufio.NewReaderSize(out, 1<<16)
	for {
		raw, err := readMessage(in)
		if err != nil {
			if err != io.EOF {
				log.Printf("DevTools pipe: %v", err)
			}
			return
		}
		raw, frame := cutFrame(raw)
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m.ID == 0 {
			onEvent(m, frame)
			continue
		}
		d.sendMu.Lock()
		ch := d.waiting[m.ID]
		d.sendMu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

// readMessage returns the next message without the NUL, or nothing if it is too long.
func readMessage(in *bufio.Reader) ([]byte, error) {
	var raw []byte
	for {
		part, err := in.ReadSlice(0)
		if len(raw) <= maxMessage {
			raw = append(raw, part...)
		}
		switch {
		case err == bufio.ErrBufferFull: // more of it follows
		case err != nil:
			return nil, err
		case len(raw) > maxMessage:
			return nil, nil
		default:
			return raw[:len(raw)-1], nil
		}
	}
}

// cutFrame takes the base64-encoded JPEG out of a picture event before the JSON is parsed.
// On a slow CPU it matters that the parser does not scan those hundreds of KB twice.
func cutFrame(raw []byte) (rest, frame []byte) {
	const key = `"data":"`
	if !bytes.HasPrefix(raw, []byte(`{"method":"Page.screencastFrame"`)) {
		return raw, nil
	}
	i := bytes.Index(raw, []byte(key))
	if i < 0 {
		return raw, nil
	}
	i += len(key)
	n := bytes.IndexByte(raw[i:], '"')
	if n < 0 {
		return raw, nil
	}
	frame = make([]byte, base64.StdEncoding.DecodedLen(n))
	size, err := base64.StdEncoding.Decode(frame, raw[i:i+n])
	if err != nil {
		return raw, nil
	}
	return append(raw[:i:i], raw[i+n:]...), frame[:size]
}
