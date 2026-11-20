package examples_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests run the example programs against a NeferWL compositor started
// headless in an isolated runtime directory, and are skipped unless
// NEFERCLIENT_HEADLESS names its binary. The lock example only ever talks to
// that nested compositor: the child environment is stripped of the caller's
// session variables, and the session's Wayland display must be a bare socket
// name and its control socket must live inside the test's own runtime
// directory, so WAYLAND_DISPLAY is an absolute path into that directory (an
// absolute WAYLAND_DISPLAY is how the example finds it). Never point these
// tests at a real session.

var envDrop = []string{"DISPLAY=", "WAYLAND_DISPLAY=", "WAYLAND_SOCKET=", "NOTIFY_SOCKET=", "DBUS_SESSION_BUS_ADDRESS=",
	"XDG_RUNTIME_DIR=", "XDG_CONFIG_HOME=", "XDG_DATA_HOME=", "XDG_STATE_HOME=", "XDG_SESSION_", "XDG_VTNR=", "XDG_SEAT=",
	"XDG_CURRENT_DESKTOP=", "NIRI_SOCKET=", "SWAYSOCK=", "HYPRLAND_INSTANCE_SIGNATURE=", "NEFERWL_"}

func cleanEnv() []string {
	var out []string
next:
	for _, e := range os.Environ() {
		for _, p := range envDrop {
			if strings.HasPrefix(e, p) {
				continue next
			}
		}
		out = append(out, e)
	}
	return out
}

func must(t *testing.T, err error, what ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("%v: %v", fmt.Sprint(what...), err)
	}
}

// syncBuffer is a bytes buffer safe for the copying goroutine of exec and the
// test goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type compositor struct {
	bin, id, socket, shots string
	env                    []string
}

// startHeadless starts a NeferWL session in an isolated environment and
// returns once it reports ready. The session is removed in the cleanup.
func startHeadless(t *testing.T) *compositor {
	t.Helper()
	bin := os.Getenv("NEFERCLIENT_HEADLESS")
	if bin == "" {
		t.Skip("set NEFERCLIENT_HEADLESS to a NeferWL binary")
	}
	bin, err := filepath.Abs(bin)
	must(t, err)
	root := t.TempDir()
	dirs := map[string]string{}
	for _, name := range []string{"run", "config", "data", "state", "shots"} {
		dirs[name] = filepath.Join(root, name)
		must(t, os.Mkdir(dirs[name], 0o700))
	}
	env := append(cleanEnv(), "XDG_RUNTIME_DIR="+dirs["run"], "XDG_CONFIG_HOME="+dirs["config"],
		"XDG_DATA_HOME="+dirs["data"], "XDG_STATE_HOME="+dirs["state"])
	c := &compositor{bin: bin, id: fmt.Sprintf("nc%x", time.Now().UnixNano()&0xffffffffff),
		shots: dirs["shots"], env: env}
	logPath := filepath.Join(dirs["state"], "neferwl", "sessions", c.id, "latest.log")
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			t.Logf("neferwl log:\n%s", b)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if out, err := c.run(ctx, "session", "rm", c.id); err != nil && !strings.Contains(string(out), "is not live") {
			t.Errorf("session rm: %v: %s", err, out)
		}
		if pids := killLeftovers(dirs["run"]); len(pids) > 0 {
			t.Errorf("killed leftover processes %v", pids)
		}
	})
	out, err := c.run(context.Background(), "session", "new", "--id", c.id, "--size", "640x480", "--ttl", "60s",
		"--", "--no-xwayland", "--no-terminal")
	must(t, err, "session new: ", string(out))
	var ready struct{ Wayland, Control string }
	must(t, json.Unmarshal(lastLine(out), &ready), "readiness: ", string(out))
	if ready.Wayland == "" || ready.Control == "" {
		t.Fatalf("incomplete readiness: %s", out)
	}
	if filepath.Base(ready.Wayland) != ready.Wayland || !strings.HasPrefix(ready.Control, dirs["run"]+"/") {
		t.Fatalf("session is not inside the isolated runtime directory %q: %s", dirs["run"], out)
	}
	c.socket = filepath.Join(dirs["run"], ready.Wayland)
	if info, err := os.Stat(c.socket); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("no Wayland socket at %q: %v", c.socket, err)
	}
	return c
}

// lastLine returns the last non-empty line of b.
func lastLine(b []byte) []byte {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return []byte(lines[len(lines)-1])
}

// killLeftovers kills any process still holding the isolated runtime
// directory in its environment, in case session rm could not stop it, and
// returns their PIDs.
func killLeftovers(run string) []int {
	var killed []int
	procs, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, p := range procs {
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), "XDG_RUNTIME_DIR="+run+"\x00") {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(p, "/proc/%d/environ", &pid); err == nil && pid != os.Getpid() {
			if syscall.Kill(pid, syscall.SIGKILL) == nil {
				killed = append(killed, pid)
			}
		}
	}
	return killed
}

// run runs a neferwl command in the isolated environment.
func (c *compositor) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Env = c.env
	return cmd.CombinedOutput()
}

// control runs a control command against this session and fails on error.
func (c *compositor) control(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := c.run(ctx, append([]string{"-s", c.id}, args...)...)
	must(t, err, strings.Join(args, " "), ": ", string(out))
}

// build compiles one example into a temporary directory.
func build(t *testing.T, pkg string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), filepath.Base(pkg))
	out, err := exec.Command("go", "build", "-o", exe, pkg).CombinedOutput()
	must(t, err, string(out))
	return exe
}

// command prepares an example to run against c, and only against c.
func (c *compositor) command(ctx context.Context, exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	// slices.Concat copies: c.env is never aliased or modified.
	cmd.Env = slices.Concat(c.env, []string{"WAYLAND_DISPLAY=" + c.socket})
	return cmd
}

func near(a, b uint32) bool {
	d := int(a>>8) - int(b>>8)
	return d >= -2 && d <= 2
}

// hasColor reports whether the PNG has the (r, g, b) colour, tolerance 2 per
// channel, at (x, y).
func hasColor(t *testing.T, path string, x, y int, r, g, b uint8) bool {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil { // a frame being written when we look
		return false
	}
	if !image.Pt(x, y).In(img.Bounds()) {
		return false
	}
	pr, pg, pb, _ := img.At(x, y).RGBA()
	return near(pr, uint32(r)<<8) && near(pg, uint32(g)<<8) && near(pb, uint32(b)<<8)
}

// waitButton waits until a screenshot shows the layer example's button: it is
// 200x40 logical pixels at (10, 40) of a surface placed at the output's
// top-left corner, filled with #2060c0. It samples near the bottom-right
// corner, away from the label, and looks through every screenshot because the
// program may already have exited.
func waitButton(t *testing.T, c *compositor, detail func() string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		shots, _ := filepath.Glob(filepath.Join(c.shots, "frame-*.png"))
		for _, p := range shots {
			if hasColor(t, p, 200, 75, 0x20, 0x60, 0xc0) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no screenshot (of %d) has the button colour at (200, 75): %s", len(shots), detail())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lineReader reads the program's stdout line by line, copying it into all when
// non-nil. expect fails the test unless the next line is want before ctx ends.
func lineReader(ctx context.Context, t *testing.T, stdout io.Reader, all *syncBuffer, stderr *syncBuffer) (expect func(want string), lines <-chan string) {
	ch := make(chan string, 8)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if all != nil {
				_, _ = all.Write(append(sc.Bytes(), '\n'))
			}
			select {
			case ch <- sc.Text():
			case <-ctx.Done(): // the test is over: do not block
				return
			}
		}
	}()
	expect = func(want string) {
		t.Helper()
		select {
		case l := <-ch:
			if l != want {
				t.Fatalf("got %q, want %q: %s", l, want, stderr.String())
			}
		case <-ctx.Done():
			t.Fatalf("timeout waiting for %q: %s", want, stderr.String())
		}
	}
	return expect, ch
}

func TestHeadlessLayer(t *testing.T) {
	exe := build(t, "./layer")
	c := startHeadless(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c.control(t, "shot", "--every-frame", "--dir", c.shots)
	cmd := c.command(ctx, exe, "-frames", "20")
	out, err := cmd.CombinedOutput()
	must(t, err, string(out))
	waitButton(t, c, func() string { return string(out) })
	c.control(t, "shot", "--stop")
}

// TestHeadlessLayerInputRegion checks that the layer example forwards the
// view's input rectangle to the compositor: NeferWL only delivers pointer
// events to the surface inside the button, not over the label above it.
func TestHeadlessLayerInputRegion(t *testing.T) {
	exe := build(t, "./layer")
	c := startHeadless(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := c.command(ctx, exe, "-log-pointer") // runs until killed
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	var stderr syncBuffer
	cmd.Stderr = &stderr
	c.control(t, "shot", "--every-frame", "--dir", c.shots)
	must(t, cmd.Start())
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	expect, _ := lineReader(ctx, t, stdout, nil, &stderr)

	// The region is committed with the first buffer, so once the button is
	// visible in a screenshot the compositor knows it.
	waitButton(t, c, stderr.String)
	c.control(t, "shot", "--stop")

	// (50, 20) is over the label, outside the input region: the surface sees
	// nothing. (100, 60) is over the button: the first event the program
	// prints is its enter, so the label position did not enter earlier.
	// Back on the label, the pointer leaves the surface again.
	c.control(t, "move", "50", "20")
	c.control(t, "move", "100", "60")
	expect("pointer enter 100 60")
	c.control(t, "move", "50", "20")
	expect("pointer leave")
}

func TestHeadlessLock(t *testing.T) {
	exe := build(t, "./lock")
	c := startHeadless(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := c.command(ctx, exe)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	var stderr syncBuffer
	cmd.Stderr = &stderr
	must(t, cmd.Start())
	// Wait runs once: here, after the program is done, or from the cleanup if
	// the test fails first (the context kill ends the process).
	var waitOnce sync.Once
	var waitErr error
	wait := func() error {
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}
	t.Cleanup(func() { cancel(); _ = wait() })
	var all syncBuffer // everything the program printed on stdout
	expect, lines := lineReader(ctx, t, stdout, &all, &stderr)
	expect("locked")
	expect("focused") // the keyboard reached a lock surface: typing is safe
	t.Run("unlock", func(t *testing.T) {
		// Remove this skip once NeferWL has a test input route during a lock.
		t.Skip("NeferWL refuses control input while locked (docs/control.md Security); no test input route during a lock")
		// Only the nested compositor receives this input; it types into the
		// password field (shown masked) and presses Enter.
		c.control(t, "type", "abc")
		c.control(t, "key", "Return")
		expect("unlocked")
		for range lines { // drain until the program closes stdout
		}
		must(t, wait(), stderr.String())
		// The typed text must not leak to the program's output.
		if strings.Contains(all.String(), "abc") || strings.Contains(stderr.String(), "abc") {
			t.Fatal("the typed text appears in the program output")
		}
	})
	// Stop the session; quit is accepted even while it is locked.
	rmCtx, rmCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer rmCancel()
	out, err := c.run(rmCtx, "session", "rm", c.id)
	must(t, err, "session rm: ", string(out))
}
