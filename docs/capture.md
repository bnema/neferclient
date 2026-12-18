# Toplevel and output capture

The `bnema.dev/neferclient/capture` package lists foreign toplevels and captures a single window or a whole output into a caller-owned buffer. A toplevel capture excludes layer-shell surfaces drawn over the window; output capture shows the output scene, subject to compositor omissions. Neither includes the cursor.

Listing uses `ext_foreign_toplevel_list_v1`. Toplevel capture uses `ext_foreign_toplevel_image_capture_source_manager_v1`; whole-output capture uses `ext_output_image_capture_source_manager_v1`. Both use `ext_image_copy_capture_manager_v1` and `wl_shm` for the frame copy.

## Scope

- Listing: toplevel `ID`, `Identifier`, `AppID` and `Title`, from `Lister.Toplevels()`.
- Capture: one frame of a toplevel or output into a `Frame`, as `argb8888` or `xrgb8888`.
- Not provided: continuous capture, DMA-BUF, cursor capture, virtual input, any allowlist or session policy.

Authorization belongs to the compositor. A refusal comes back as `ErrDenied`.

## Why the other adapters are omitted

Compared with what a NeferWL control socket already offers (headless sessions, and desktop sessions once NV-05 lands):

| Need | Control socket | neferclient | Decision |
|---|---|---|---|
| Inject keys, text, pointer | Yes: `inject` (key, type, pointer, swipe), gated by capabilities (NV-05) | no | **Omitted.** `virtualkeyboard` and `wlrvirtualpointer` exist in the bindings, but a client built on them would duplicate control input and, on NeferWL, bypass the NV-05 grants. Revisit for non-NeferWL compositors only. |
| Capture a whole output | Yes: `shot` (PNG of the presented scene, selected by output name) | `NewOutputCapturer` | Supports a reusable shm frame selected by output global. |
| Capture one window without overlays | No: `shot` only selects an output | `NewCapturer` | Supports capture of a single foreign toplevel. |
| Target a window for input | `do --target mark:NAME` only | n/a | Out of scope (session policy). |

Evidence: `internal/adapters/control/control.go` (ops `do`, `inject`, `shot`; `target must be mark:NAME`) and `shot.go` (`Output` is the only selector) in neferwl.

## Authorization

NeferWL allows capture only when the session is unlocked, the client is not sandboxed, and the executable behind the connection holds `capture` in `/etc/neferwl/permissions`. NeferWL checks at session creation and again per frame. Listing toplevels requires `windows`. An invalid permissions file denies everyone.

Without a `capture` grant, `Capture` returns `ErrDenied`. See [NeferWL permissions](https://git.bnema.dev/neferwl/src/branch/main/docs/permissions.md) for grant management.

## Usage

Everything runs on the connection's owner goroutine, like the rest of neferclient. `Capture` dispatches the connection's events while it waits, and hands them to the `Handler` you pass to `NewCapturer` or `NewOutputCapturer` (nil discards them).

Toplevel `Capture` also calls `Lister.Dispatch`, which replaces the slice `Lister.Toplevels()` returned. Keep the `Toplevel` values you need (they are copies), not the slice: do not range over an old `Toplevels()` result across a `Capture` call.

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

For whole-output capture, take the `Global` of an output from `conn.Outputs()` and pass it to `Capture`. The output capturer applies a bounded batch of pending connection events before resolving the global.

```go
outputCapturer, err := capture.NewOutputCapturer(conn, nil)
if err != nil {
	return fmt.Errorf("output capturer: %w", err)
}
defer outputCapturer.Close()

var frame capture.Frame
if err := outputCapturer.Capture(ctx, global, &frame); err != nil {
	return err
}
use(frame.Pix, frame.Width, frame.Height, frame.Stride, frame.Format)
```

### Errors

| Error | Meaning |
|---|---|
| `ErrUnsupported` | A required global is missing (also matches `*neferclient.CapabilityError`), or the compositor offers no `argb8888`/`xrgb8888` shm format. |
| `ErrDenied` | The compositor refused: the session was stopped before constraints while the source is available, or the frame failed for an unknown reason, or after two `buffer_constraints` failures. |
| `ErrGone` | The toplevel or output is unavailable, including when removal stops a session or frame. No capture request is sent for an unknown source. |
| `ErrStopped` | The capture session was stopped while the source is still available. |
| `neferclient.ErrClosed` | The capturer is closed. |
| `ctx.Err()` | `ctx` ended first. The source, session and frame are destroyed. |

Transport and binding errors are wrapped with the failing step (`capture: create session: ...`) and keep their cause for `errors.Is` and `errors.As`; always match the sentinels with `errors.Is`.

A `buffer_constraints` failure is retried once, at once, with the latest constraints the compositor sent (it sends new ones before the failure, or none when the size did not change), before `ErrDenied`. A buffer larger than the protocol can describe (int32 sizes) is `ErrUnsupported`.

### Allocations

The shm buffer is reused while the source keeps its size and format, and `Frame.Pix` is reused when it is large enough. A same-size capture still allocates a small constant number of objects (12 measured: the source, session and frame proxies of the generated bindings, and wlturbo's entries for destroyed objects), independent of the image size. `TestAllocCaptureSteady` and `TestAllocOutputCapture` guard that.

## Tests

The package tests need no compositor: `make check` and `make race` drive the code over a socketpair with the `wireServer` harness (root `capture_*_wire_test.go`).

The headless tests start a NeferWL in an isolated runtime directory:

```sh
NEFERCLIENT_HEADLESS=$(which neferwl) go test -run Headless ./capture
```

They map a toplevel filled with colour A and a layer-shell overlay filled with colour B over it, then check:

- **denial**: the test binary lacks `capture` in `/etc/neferwl/permissions`, so `Capture` returns `ErrDenied`;
- **wrong target**: capturing a closed toplevel returns `ErrGone`;
- **cancellation**: cancelling the context leaves the compositor healthy and the connection usable.

The positive case checks that the frame holds only colour A and none of the overlay. It is skipped by default and requires `capture,windows` for the test binary. Run it **only in a throwaway VM or container**. Build the binary at a fixed absolute path, grant it access for one hour, then run that same binary:

```sh
test_binary="$PWD/capture.test"
go test -c -o "$test_binary" ./capture
sudo neferwl permission add --for 1h -- "$test_binary" capture,windows
NEFERCLIENT_CAPTURE_ALLOWED=1 NEFERCLIENT_HEADLESS=$(command -v neferwl) \
  "$test_binary" -test.run '^TestHeadlessCaptureWithoutOverlay$' -test.v
```
