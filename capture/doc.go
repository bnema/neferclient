// Package capture lists foreign toplevels and captures individual toplevels
// (without overlays) or whole outputs into caller-owned shm frames.
//
// Authorization is the compositor's job: the package holds no allowlist or
// session policy and reports a refusal as [ErrDenied]. Like the rest of
// neferclient, every call runs on the owner goroutine and the package returns
// errors without logging.
package capture
