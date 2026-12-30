package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const chromiumLog = varDir + "/chromium.log"

// options come from the user's browser when it opens the window.
type options struct {
	W, H  int
	Scale int    // 1, or 2 for sharp text on high-resolution screens
	Lang  string // e.g. en-US,en,ko
	TZ    string // e.g. Europe/London
}

var (
	langRE = regexp.MustCompile(`^[a-zA-Z\d]+(-[a-zA-Z\d]+)*(,[a-zA-Z\d]+(-[a-zA-Z\d]+)*)*$`)
	tzRE   = regexp.MustCompile(`^[a-zA-Z]+([-+/_][a-zA-Z\d]+)*$`)
)

func (o *options) clean() {
	if o.Scale != 2 {
		o.Scale = 1
	}
	if len(o.Lang) > 100 || !langRE.MatchString(o.Lang) {
		o.Lang = "en-US,en"
	}
	if len(o.TZ) > 50 || !tzRE.MatchString(o.TZ) {
		o.TZ = "UTC"
	}
}

// browser is a running Chromium together with the state of its tabs and picture.
type browser struct {
	*devtools
	opt options
	pid int

	mu       sync.Mutex
	changed  chan struct{} // closed and replaced on every change, which wakes waiting polls
	stateSeq int64

	// tabs (tabs.go)
	tabs      []*tab
	cur       *tab
	dlgSeq    int64
	note      string // a notice shown for a moment
	noteSeq   int64
	certs     []certError
	certAllow map[string]bool // the user's decision for each host with a bad certificate
	clicked   time.Time       // when the user last clicked something that opens a tab

	// picture (screen.go)
	w, h     int
	frame    []byte
	frameSeq int64
	ack      json.RawMessage // tells Chromium that the window has taken this picture
	casting  bool            // Chromium is sending pictures of the current tab
	takenAt  time.Time       // when the window last took a picture

	// input (input.go)
	inputAt        time.Time // time of the last input
	mouseX, mouseY float64
	cursor         string // cursor shape under the mouse
}

func startBrowser(profile string, o options) (*browser, error) {
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, err
	}
	// Chromium reads commands from fd 3 and writes results to fd 4.
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		cmdR.Close()
		cmdW.Close()
		return nil, err
	}
	cmd := exec.Command(chromium+"/chromium", chromiumArgs(profile, o)...)
	cmd.Dir = varDir
	cmd.Env = []string{
		"HOME=" + varDir, "TMPDIR=/tmp", "PATH=/usr/bin:/bin", "LANG=C.UTF-8",
		"TZ=" + o.TZ, "FONTCONFIG_FILE=" + chromium + "/fonts.conf",
	}
	if f, err := os.Create(chromiumLog); err == nil {
		cmd.Stderr = f
		defer f.Close()
	}
	cmd.ExtraFiles = []*os.File{cmdR, outW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}

	b := &browser{
		devtools:  &devtools{in: cmdW, done: make(chan struct{}), waiting: map[int]chan message{}},
		opt:       o,
		changed:   make(chan struct{}),
		certAllow: map[string]bool{},
	}
	b.w, b.h = clampSize(o.W, o.H)
	started := make(chan error)
	go func() {
		// Pdeathsig and the settings below apply to a thread. Keep this goroutine on one
		// thread until Chromium has exited; the thread then ends with the goroutine.
		runtime.LockOSThread()
		const prSetNoNewPrivs = 38 // Chromium must not gain rights through setuid programs
		syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
		// A low priority keeps heavy pages from slowing down the NAS.
		syscall.Setpriority(syscall.PRIO_PROCESS, 0, 5)
		err := cmd.Start()
		cmdR.Close()
		outW.Close()
		if err == nil {
			b.pid = cmd.Process.Pid
		}
		started <- err
		if err != nil {
			return
		}
		err = cmd.Wait()
		syscall.Kill(-b.pid, syscall.SIGKILL) // child processes that are left over
		cmdW.Close()
		close(b.done)
		log.Printf("Chromium process ended: %v", err)
	}()
	if err := <-started; err != nil {
		cmdW.Close()
		outR.Close()
		return nil, err
	}
	go b.readLoop(outR, b.onEvent)

	// Attach to every tab that opens from now on. Popups become tabs as well.
	if err := b.call("", "Target.setAutoAttach", obj{
		"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true,
		"filter": []obj{{"type": "page"}},
	}, nil, time.Minute); err != nil {
		b.stop()
		out, _ := os.ReadFile(chromiumLog)
		return nil, fmt.Errorf("%w\n%s", err, out[max(0, len(out)-1000):])
	}
	b.send("", "Browser.setDownloadBehavior", obj{"behavior": "deny", "eventsEnabled": true})
	return b, nil
}

func chromiumArgs(profile string, o options) []string {
	args := []string{
		"--remote-debugging-pipe",
		// The sandbox needs user namespaces and seccomp, which DSM's kernel does not have.
		"--no-sandbox",
		// To make up for that a little, turn off V8's optimizing compilers, where many
		// vulnerabilities are found. Chrome's "V8 security" setting does the same. Only pages
		// that compute a lot become slower.
		"--js-flags=--disable-optimizing-compilers",
		// Every site gets its own processes, as in desktop Chrome. Otherwise a page could keep
		// another site from drawing and show its own picture under that site's address.
		"--site-per-process",
		// A site can store about 800 MB. The default is more than half of the volume.
		"--enable-features=StorageQuotaSettings:PoolSizeBytes/1073741824",
		// A person is using this browser. Some sites refuse logins if it says it is automated.
		"--disable-blink-features=AutomationControlled",

		// There is no graphics card. Drawing in the main process saves memory.
		"--in-process-gpu", "--disable-gpu", "--disable-software-rasterizer",
		// Fewer pictures have to be sent.
		"--force-prefers-reduced-motion", "--disable-smooth-scrolling",
		// Not needed for viewing web pages.
		"--disable-breakpad", "--disable-sync", "--disable-component-update", "--disable-background-networking",
		"--mute-audio", "--no-first-run", "--password-store=basic",
		// Only fatal errors. Pages can cause any number of the others and fill the volume.
		"--enable-logging=stderr", "--log-level=3",

		"--user-data-dir=" + profile,
		"--disk-cache-size=104857600",
		"--user-agent=" + userAgent(),
		"--accept-lang=" + o.Lang,
		"--lang=" + strings.Split(o.Lang, ",")[0],
		fmt.Sprintf("--force-device-scale-factor=%d", o.Scale),
	}
	if f, err := os.CreateTemp("/dev/shm", "lonelystar"); err != nil {
		args = append(args, "--disable-dev-shm-usage")
	} else {
		f.Close()
		os.Remove(f.Name())
	}
	return append(args, newTab)
}

func chromiumMajor() string {
	major, _, _ := strings.Cut(chromiumVersion(), ".")
	return major
}

// userAgent has the same form as in desktop Chrome. The default says "HeadlessChrome", which
// some sites block.
func userAgent() string {
	return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + chromiumMajor() + ".0.0.0 Safari/537.36"
}

// stop asks Chromium to exit, so that it saves its cookies, and kills it if that takes too
// long.
func (b *browser) stop() {
	go b.send("", "Browser.close", nil)
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
		syscall.Kill(-b.pid, syscall.SIGKILL)
		<-b.done
	}
}
