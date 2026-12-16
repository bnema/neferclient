# Toplevel capture

The `bnema.dev/neferclient/capture` package lists foreign toplevels and captures one of them into a caller-owned buffer. The source is a single window, so layer-shell surfaces drawn over it (a pill, an overlay) are not in the image.

It uses `ext_foreign_toplevel_list_v1`, `ext_foreign_toplevel_image_capture_source_manager_v1`, `ext_image_copy_capture_manager_v1` and `wl_shm`. A frame is one shm copy, without the cursor.

## Scope

- Listing: toplevel `ID`, `Identifier`, `AppID` and `Title`, from `Lister.Toplevels()`.
- Capture: one frame of one toplevel into a `Frame`, as `argb8888` or `xrgb8888`.
- Not provided: continuous capture, DMA-BUF, cursor capture, output capture, virtual input, any allowlist or session policy.

Authorization belongs to the compositor. A refusal comes back as `ErrDenied`.

## Why the other adapters are omitted

Compared with what a NeferWL control socket already offers (headless sessions, and desktop sessions once NV-05 lands):

| Need | Control socket | neferclient | Decision |
|---|---|---|---|
| Inject keys, text, pointer | Yes: `inject` (key, type, pointer, swipe), gated by capabilities (NV-05) | no | **Omitted.** `virtualkeyboard` and `wlrvirtualpointer` exist in the bindings, but a client built on them would duplicate control input and, on NeferWL, bypass the NV-05 grants. Revisit for non-NeferWL compositors only. |
| Capture a whole output | Yes: `shot` (PNG of the presented scene, selected by output name) | no | **Omitted**, redundant. |
| Capture one window without overlays | No: `shot` only selects an output | no | **Added**: this package. |
| Target a window for input | `do --target mark:NAME` only | n/a | Out of scope (session policy). |

Evidence: `internal/adapters/control/control.go` (ops `do`, `inject`, `shot`; `target must be mark:NAME`) and `shot.go` (`Output` is the only selector) in neferwl.

## Authorization

NeferWL decides in one place whether a client may capture: the session is not locked, the client is not sandboxed, and the executable behind the connection is listed in `/etc/neferwl/capture-allow` (a `*` line allows everyone; an invalid file allows nobody). The check is made for the session and again per frame.

The program that calls `Capture` must therefore be listed there. **NeferVox must be added to that file** to capture. Without it, `Capture` returns `ErrDenied`.

## Usage

Everything runs on the connection's owner goroutine, like the rest of neferclient. `Capture` dispatches the connection's events while it waits, and hands them to the `Handler` you pass to `NewCapturer` (nil discards them).

`Capture` also calls `Lister.Dispatch`, which replaces the slice `Lister.Toplevels()` returned. Keep the `Toplevel` values you need (they are copies), not the slice: do not range over an old `Toplevels()` result across a `Capture` call.

```go
conn, err := neferclient.Connect(ctx, "")
if err != nil {
	return fmt.Errorf("connect: %w", err)
}
defer conn.Close()

lister, err := capture.NewLister(conn)
if err != nil {
	return fmt.Errorf("toplevel list: %w", err) // errors.Is(err, capture.ErrUnsupported)
}
defer lister.Close()
capturer, err := capture.NewCapturer(conn, lister, nil)
if err != nil {
	return fmt.Errorf("capturer: %w", err)
}
defer capturer.Close()

// Apply the compositor's events until the toplevel you want is listed.
var target capture.Toplevel
for target.ID == 0 {
	select {
	case <-conn.Wake():
		if err := conn.Dispatch(nil); err != nil {
			return err
		}
	case <-lister.Changed():
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := lister.Dispatch(); err != nil {
		return err
	}
	for _, t := range lister.Toplevels() { // valid until the next lister.Dispatch
		if t.AppID == "firefox" {
			target = t // a copy: the slice is not kept
		}
	}
}

var frame capture.Frame // reuse it: Pix is only reallocated when it is too small
for range 10 {
	switch err := capturer.Capture(ctx, target, &frame); {
	case err == nil:
		use(frame.Pix, frame.Width, frame.Height, frame.Stride, frame.Format)
	case errors.Is(err, capture.ErrGone):
		return nil // the toplevel closed, or the handle is stale
	case errors.Is(err, capture.ErrDenied):
		return fmt.Errorf("not allowed to capture: %w", err)
	default:
		return err // ErrStopped, ErrUnsupported, ctx.Err(), transport errors
	}
}
```

### Errors

| Error | Meaning |
|---|---|
| `ErrUnsupported` | A required global is missing (also matches `*neferclient.CapabilityError`), or the compositor offers no `argb8888`/`xrgb8888` shm format. |
| `ErrDenied` | The compositor refused: the session was stopped before a frame while the toplevel is alive, or the frame failed for an unknown reason, or after two `buffer_constraints` failures. |
| `ErrGone` | The toplevel is closed or the handle is stale, including a session or frame stopped because it closed. No request is sent for a stale handle. |
| `ErrStopped` | The capture session was stopped while the toplevel is still alive. |
| `ctx.Err()` | `ctx` ended first. The source, session and frame are destroyed. |

Transport and binding errors are wrapped with the failing step (`capture: create session: ...`) and keep their cause for `errors.Is` and `errors.As`; always match the sentinels with `errors.Is`.

A `buffer_constraints` failure is retried once, at once, with the latest constraints the compositor sent (it sends new ones before the failure, or none when the size did not change), before `ErrDenied`. A buffer larger than the protocol can describe (int32 sizes) is `ErrUnsupported`.

### Allocations

The shm buffer is reused while the toplevel keeps its size and format, and `Frame.Pix` is reused when it is large enough. A same-size capture still allocates a small constant number of objects (12 measured: the source, session and frame proxies of the generated bindings, and wlturbo's entries for destroyed objects), independent of the image size. `TestAllocCaptureSteady` guards that.

## Tests

The package tests need no compositor: `make check` and `make race` drive the code over a socketpair with the `wireServer` harness (root `capture_*_wire_test.go`).

The headless tests start a NeferWL in an isolated runtime directory:

```sh
NEFERCLIENT_HEADLESS=$(which neferwl) go test -run Headless ./capture
```

They map a toplevel filled with colour A and a layer-shell overlay filled with colour B over it, then check:

- **denial**: the test binary is not in `/etc/neferwl/capture-allow`, so `Capture` returns `ErrDenied`;
- **wrong target**: capturing a closed toplevel returns `ErrGone`;
- **cancellation**: cancelling the context leaves the compositor healthy and the connection usable.

The positive case, which checks that the frame holds only colour A and none of the overlay, is skipped by default. NeferWL reads the fixed `/etc/neferwl/capture-allow` and has no flag to change the path, so the test binary is only allowed to capture with a `*` line in that file. Run it **only in a throwaway VM or container**, never on a machine whose allowlist matters:

```sh
NEFERCLIENT_CAPTURE_ALLOWED=1 NEFERCLIENT_HEADLESS=$(which neferwl) go test -run HeadlessCaptureWithoutOverlay -v ./capture
```
