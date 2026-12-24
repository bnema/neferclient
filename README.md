# neferclient

> [!IMPORTANT]
> **Deprecated: use [`bnema.dev/libnefer/wayland`](https://git.bnema.dev/libnefer).** The Wayland client is `bnema.dev/libnefer/wayland`. Its former `gui` package is `bnema.dev/libnefer/gui/host`. This module gets no more changes; its published versions stay available.

A Wayland client toolkit library for Go: connection, outputs, surface roles, seat and DMA-BUF presentation. It does not render and holds no application policy. No cgo required.

> [!WARNING]
> **Early development.** No release yet. Expect bugs and breaking changes.

## Requirements

- Linux, kernel 6.6 or newer (DRM syncobj eventfd).
- A compositor advertising `zwp_linux_dmabuf_v1` (v4) and `wp_linux_drm_syncobj_manager_v1`.
- `libxkbcommon` at runtime for keyboard input.

## Usage

The core package does not render. The `gui` subpackage hosts a [NeferGUI](https://github.com/bnema/nefergui) view on a surface: it builds the renderer from dmabuf feedback, presents on frame callbacks, releases buffers and forwards input and the cursor. Programs that do not import `gui` build without NeferGUI. The loop runs on one owner goroutine:

```go
conn, err := neferclient.Connect(ctx, "")
if err != nil {
	return fmt.Errorf("connect: %w", err)
}
defer conn.Close()
surf, err := conn.NewLayerSurface(neferclient.LayerConfig{Level: neferclient.LayerTop, Width: 240, Height: 90})
if err != nil {
	return fmt.Errorf("layer surface: %w", err)
}
s := gui.NewSurface(conn, surf, gui.Config{InputRegion: true}, &model, view)
defer s.Close()
router := gui.NewRouter(app) // app: a neferclient.Handler for the events no surface takes
router.Add(s)
for {
	select {
	case <-conn.Wake():
		if err := conn.Dispatch(router); err != nil {
			return fmt.Errorf("dispatch: %w", err)
		}
	case <-s.Wake(): // the renderer has work (animations, async results)
	case <-s.Timer(): // a frame waits for a buffer or an animation deadline
	case <-ctx.Done():
		return nil
	}
	if err := s.Draw(); err != nil {
		return fmt.Errorf("draw: %w", err)
	}
}
```

`gui.Config` hooks (`OnPointer`, `OnKey`, `OnInput`) let the app see or consume events first; `Surface.SetZoom` scales the view. Hosted surfaces watch their release eventfds under ids with the surface ID in the high 32 bits, so ids an app passes to `Conn.WatchFD` itself must fit in 32 bits: `Router` sends those to the app and drops unknown high-bit ids. Apps with their own build path can use the converters (`gui.PointerInput`, `gui.KeyInput`, `gui.Cursor`, ...) alone.

### Popups

`Conn.NewPopup` creates an `xdg_popup` on a layer surface, a toplevel or another popup: a menu or tooltip placed relative to an anchor rectangle of its parent. With `Grab` the popup takes the keyboard and the compositor dismisses it on a click outside; the grab needs the `PointerEvent.Serial` of the button press that opened it. The compositor can dismiss a popup at any time, so a handler must implement `PopupDone` (embedded `NopHandler` ignores it) and close the popup; close popups before their parent.

```go
func (h *handler) Pointer(ev *neferclient.PointerEvent) {
	if ev.Kind != neferclient.PointerButton || !ev.Pressed {
		return
	}
	popup, err := h.conn.NewPopup(neferclient.PopupConfig{
		Parent: h.bar, // a layer surface
		Place: neferclient.PopupPlacement{
			Anchor: neferclient.Rect{X: 100, Y: 0, Width: 24, Height: 30}, // on the parent, logical px
			Edge:   neferclient.EdgeBottom, Gravity: neferclient.EdgeBottomRight,
			Adjust: neferclient.AdjustSlideX | neferclient.AdjustFlipY,
			Width:  200, Height: 120,
		},
		Grab: true, Serial: ev.Serial,
	})
	if err != nil {
		h.err = err
		return
	}
	h.popup = popup // presentable after Configure, like any surface
}

func (h *handler) PopupDone(id neferclient.SurfaceID) {
	if h.popup != nil && h.popup.ID() == id {
		h.err = h.popup.Close()
		h.popup = nil
	}
}
```

`Surface.Reposition` moves a mapped popup (`xdg_wm_base` version 3).

- [`examples/layer`](examples/layer): a layer surface with a counter button.
- [`examples/lock`](examples/lock): a session lock with a masked password field. It is a demo and authenticates nothing; read its header before running it.

Run them against a compositor with `cd examples && go run ./layer`. `make examples-check` builds, vets and lints them; the headless test needs a NeferWL binary: `cd examples && NEFERCLIENT_HEADLESS=/usr/sbin/neferwl go test -run Headless ./...`.

### Toplevel and output capture

The `capture` package lists foreign toplevels and captures a single window without overlays via `capture.NewCapturer`, or a whole output by registry global via `capture.NewOutputCapturer`. Both copy into reusable shm frames without the cursor. On the NeferWL desktop and in persistent headless sessions, capture requires an unlocked session, an unsandboxed client, and a `capture` grant for its executable in `/etc/neferwl/permissions`; listing toplevels requires `windows`. See [docs/capture.md](docs/capture.md).

## License

MIT
