// Command lock shows an ext-session-lock-v1 session lock with a password
// field, drawn by NeferGUI.
//
// THIS IS A DEMO, NOT A SCREEN LOCKER. It performs no authentication: pressing
// Enter unlocks the session whatever was typed, so anyone at the keyboard can
// open it. Do not use it, or code copied from it, to protect a real session. A
// real locker must verify the secret (PAM, for example) before it calls
// Lock.Unlock. Run it on a real session only if you accept that.
//
// The typed text goes into a neferclient.SecretBuffer, never into the view or
// the renderer: the field shows Node.Masked with the count from
// SecretBuffer.Len(). The program never converts the secret to a string and
// never prints it; the buffer is wiped on unlock and on exit.
//
// The program prints "locked", "focused" (the keyboard reached a lock surface)
// and "unlocked" on standard output as progress markers; the headless test
// waits for them. It never prints anything typed.
//
// All logic runs on the owner goroutine, inside or right after Conn.Dispatch.
// The lock needs one surface per output: each is a gui.Surface with its own
// renderer, and one gui.Router feeds them all.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/gui"
	"bnema.dev/nefergui"
)

const keysymReturn, keysymKPEnter = 0xff0d, 0xff8d // xkb keysyms

// pendingRetry is how long the loop waits before drawing again while a built
// frame waits for the GPU (Renderer.Pending).
const pendingRetry = 2 * time.Millisecond

// model is what the view reads. The secret stays in its buffer; the view only
// asks for its length.
type model struct{ secret *neferclient.SecretBuffer }

func view(f *nefergui.Frame, m *model) {
	root := f.Root().Column(nefergui.Inline("padding:40px;gap:12px;color:#ffffff;background:#101820"))
	root.Heading("Session locked (demo: no authentication)")
	root.Text("Type anything, then press Enter to unlock.")
	field := root.Row(nefergui.Inline("width:320px;height:36px;padding:6px;background:#203040;border:1px solid #6080a0"))
	field.Masked(m.secret.Len()) // bullets only: the view never sees the text
}

// screen is the lock surface of one output.
type screen struct {
	output uint32 // wl_output registry name (Output.Global)
	s      *gui.Surface[model]
}

type app struct {
	neferclient.NopHandler

	conn    *neferclient.Conn
	router  *gui.Router
	lock    *neferclient.Lock
	secret  *neferclient.SecretBuffer
	model   model
	screens []screen

	locked, unlocked bool
	err              error
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "lock:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	conn, err := neferclient.Connect(ctx, "") // WAYLAND_DISPLAY
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	a := &app{conn: conn}
	a.router = gui.NewRouter(a)
	a.secret = neferclient.NewSecretBuffer(256)
	a.model.secret = a.secret
	// Shutdown order: wipe the secret, close the connection (this drops its
	// descriptor watches and every Wayland object), then free the renderers.
	defer func() {
		a.secret.Wipe()
		err = errors.Join(err, conn.Close())
		for _, sc := range a.screens {
			err = errors.Join(err, sc.s.CloseAfterConn())
		}
	}()

	// The compositor may announce its first output just after Connect.
	for len(conn.Outputs()) == 0 {
		select {
		case <-conn.Wake():
			if err = conn.Dispatch(a.router); err != nil {
				return fmt.Errorf("dispatch: %w", err)
			}
		case <-ctx.Done():
			return nil // interrupt or SIGTERM before the lock: nothing to undo
		}
	}
	if a.lock, err = conn.Lock(); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	for _, o := range conn.Outputs() {
		if err = a.addScreen(o.Global); err != nil {
			return err
		}
	}
	// Typed text goes into the secret buffer, not into Handler.Key.
	seat := conn.Seat()
	seat.SetSecret(a.secret)
	defer seat.SetSecret(nil)

	// The number of screens changes with the outputs, so the loop does not
	// select on each Surface.Timer: it retries while a frame waits for the
	// GPU. Released buffers wake it through the connection. The view has no
	// animation and no other goroutine.
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	for !a.unlocked {
		select {
		case <-ctx.Done():
			// Interrupt or SIGTERM: a clean exit. The session stays locked,
			// because only Lock.Unlock ends a lock; the compositor decides
			// what happens to a lock whose client is gone.
			return nil
		case <-conn.Wake():
			if err = conn.Dispatch(a.router); err != nil {
				return fmt.Errorf("dispatch: %w", err)
			}
		case <-retry.C:
		}
		if a.err != nil {
			return a.err
		}
		if a.unlocked {
			break
		}
		pending := false
		for _, sc := range a.screens {
			if err = sc.s.Draw(); err != nil {
				return err
			}
			r := sc.s.Renderer()
			pending = pending || r != nil && r.Pending()
		}
		retry.Stop()
		if pending {
			retry.Reset(pendingRetry)
		}
	}
	return nil
}

func (a *app) addScreen(output uint32) error {
	surf, err := a.lock.NewSurface(output)
	if err != nil {
		return fmt.Errorf("lock surface: %w", err)
	}
	s := gui.NewSurface(a.conn, surf, gui.Config{OnKey: a.key}, &a.model, view)
	a.router.Add(s)
	a.screens = append(a.screens, screen{output: output, s: s})
	return nil
}

func (a *app) fail(err error) {
	if a.err == nil {
		a.err = err
	}
}

func (a *app) Error(err error) { a.fail(err) }

// OutputAdded: a new output must be covered too while the session is locked.
func (a *app) OutputAdded(out *neferclient.Output) {
	if a.lock == nil || a.unlocked {
		return
	}
	if err := a.addScreen(out.Global); err != nil {
		a.fail(err)
	}
}

// OutputRemoved: close the screen of that output (its renderer, release-fd
// watches and surface) and stop routing to it.
func (a *app) OutputRemoved(global uint32) {
	for i, sc := range a.screens {
		if sc.output != global {
			continue
		}
		a.router.Remove(sc.s.ID())
		a.screens = slices.Delete(a.screens, i, i+1)
		if err := sc.s.Close(); err != nil {
			a.fail(fmt.Errorf("output %d removed: %w", global, err))
		}
		return
	}
}

func (a *app) Locked() {
	a.locked = true
	fmt.Println("locked")
}

func (a *app) LockFinished() {
	a.fail(errors.Join(errors.New("the compositor refused or ended the lock"), a.lock.Close()))
}

// key runs before a key reaches a screen's renderer. Enter unlocks (DEMO: no
// authentication). Keys that produced text were already stored in the
// SecretBuffer and carry no keysym or text: they are consumed, so the renderer
// never sees the secret.
func (a *app) key(ev *neferclient.KeyEvent) bool {
	if ev.Secret {
		return true
	}
	if ev.Pressed && !ev.Repeat && (ev.Keysym == keysymReturn || ev.Keysym == keysymKPEnter) {
		a.unlock()
		return true
	}
	return false
}

// KeyboardFocus runs after the focused screen got its focus event.
func (a *app) KeyboardFocus(_ neferclient.SurfaceID, focused bool) {
	if focused {
		fmt.Println("focused")
	}
}

// SecretChanged: the buffer changed; only its length is shown, on every screen.
func (a *app) SecretChanged(int) {
	for _, sc := range a.screens {
		sc.s.Invalidate()
	}
}

// unlock ends the session lock. DEMO ONLY: nothing is verified here.
func (a *app) unlock() {
	if !a.locked || a.unlocked {
		return
	}
	a.secret.Wipe()
	if err := a.lock.Unlock(); err != nil {
		a.fail(fmt.Errorf("unlock: %w", err))
		return
	}
	a.unlocked = true
	fmt.Println("unlocked")
}
