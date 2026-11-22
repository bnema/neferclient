// Command layer shows a wlr-layer-shell surface with a counter button: the
// smallest end-to-end use of neferclient (Wayland client) and NeferGUI
// (renderer), hosted by neferclient/gui. gui.Surface builds the renderer,
// presents frames and forwards input; gui.Router sends each event to it and
// the rest to this program's handler.
//
// Everything runs on one owner goroutine: the loop in run waits for a wake-up,
// calls Conn.Dispatch, then Surface.Draw.
//
// Only the button takes pointer input: the view stages its rectangle with
// Frame.SetInputRects and gui.Config.InputRegion forwards it to the
// compositor, so the rest of the surface is click-through.
//
// With -frames N the program redraws continuously and exits after N frames
// (used by the headless test); without it, it runs until the surface is closed
// or it is interrupted. -log-pointer prints pointer enter and leave events.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/gui"
	"bnema.dev/nefergui"
)

// Layout of the surface, in logical pixels: padding, a label row, a gap, then
// the button. The headless test samples a pixel inside the button and moves the
// pointer over the label and the button at the same places.
const (
	surfaceW, surfaceH = 240, 90
	pad, labelH, gap   = 10, 20, 10
	buttonW, buttonH   = 200, 40
	buttonY            = pad + labelH + gap
	buttonColor        = "#2060c0"
)

type model struct{ count int }

// The styles and the clickable rectangle are built once from the layout
// constants, so they cannot disagree. NeferGUI does not report where a control
// was laid out; inputRects is the button. SetInputRects copies the slice.
var (
	columnStyle = nefergui.Inline(fmt.Sprintf("padding:%dpx;gap:%dpx;color:#ffffff", pad, gap))
	labelStyle  = nefergui.Inline(fmt.Sprintf("height:%dpx", labelH))
	buttonStyle = nefergui.Inline(fmt.Sprintf("width:%dpx;height:%dpx;background:%s", buttonW, buttonH, buttonColor))
	inputRects  = []nefergui.Rect{{X: pad, Y: buttonY, Width: buttonW, Height: buttonH}}
)

// view builds one frame from the model. Button.Activated is true during the
// frame built after a click.
func view(f *nefergui.Frame, m *model) {
	root := f.Root().Column(columnStyle)
	root.TextInt("Count: ", int64(m.count), labelStyle)
	if root.Button("Add one", nefergui.Key("add"), buttonStyle).Activated() {
		m.count++
	}
	if err := f.SetInputRects(inputRects); err != nil {
		panic(err) // a fixed, valid rectangle: an error is a programming bug
	}
}

// app handles the events no hosted surface takes, plus the frame count.
type app struct {
	neferclient.NopHandler // methods this program does not need

	s             *gui.Surface[model]
	frames, shown int // -frames limit and frames acknowledged so far
	done          bool
	err           error
}

func main() {
	frames := flag.Int("frames", 0, "redraw continuously and exit after this many frames (0: run until closed)")
	logPointer := flag.Bool("log-pointer", false, "print pointer enter and leave events on stdout")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *frames, *logPointer); err != nil {
		fmt.Fprintln(os.Stderr, "layer:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, frames int, logPointer bool) (err error) {
	conn, err := neferclient.Connect(ctx, "") // WAYLAND_DISPLAY
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	a := &app{frames: frames}
	// Shutdown order: close the connection first, which drops its descriptor
	// watches and destroys every Wayland object, then free the renderer.
	defer func() {
		err = errors.Join(err, conn.Close())
		if a.s != nil {
			err = errors.Join(err, a.s.CloseAfterConn())
		}
	}()
	surf, err := conn.NewLayerSurface(neferclient.LayerConfig{
		Level:    neferclient.LayerTop,
		Anchors:  neferclient.AnchorTop | neferclient.AnchorLeft,
		Width:    surfaceW,
		Height:   surfaceH,
		Keyboard: neferclient.KeyboardOnDemand,
	})
	if err != nil {
		return fmt.Errorf("layer surface: %w", err)
	}
	cfg := gui.Config{InputRegion: true}
	if logPointer {
		cfg.OnPointer = logEnterLeave
	}
	a.s = gui.NewSurface(conn, surf, cfg, &model{}, view)
	router := gui.NewRouter(a)
	router.Add(a.s)

	for !a.done {
		select {
		case <-ctx.Done():
			return nil // interrupt or SIGTERM: a clean exit
		case <-conn.Wake():
			if err = conn.Dispatch(router); err != nil {
				return fmt.Errorf("dispatch: %w", err)
			}
		case <-a.s.Wake(): // another goroutine asked for a frame
		case <-a.s.Timer(): // a frame waits for a buffer or an animation
		}
		if a.err != nil {
			return a.err
		}
		if err = a.s.Draw(); err != nil {
			return err
		}
	}
	return nil
}

// logEnterLeave prints pointer enter and leave events; it never consumes them.
func logEnterLeave(ev *neferclient.PointerEvent) bool {
	switch ev.Kind {
	case neferclient.PointerEnter:
		fmt.Printf("pointer enter %.0f %.0f\n", ev.X, ev.Y)
	case neferclient.PointerLeave:
		fmt.Println("pointer leave")
	}
	return false
}

// Frame runs after the surface saw the frame callback: with -frames it asks
// for the next frame until the limit.
func (a *app) Frame(neferclient.SurfaceID) {
	a.shown++
	if a.frames > 0 {
		if a.shown >= a.frames {
			a.done = true
			return
		}
		a.s.Invalidate()
	}
}

func (a *app) Closed(neferclient.SurfaceID) { a.done = true }

func (a *app) Error(err error) {
	if a.err == nil {
		a.err = err
	}
}
