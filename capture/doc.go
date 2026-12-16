// Package capture lists foreign toplevels and captures one of them, without
// overlays, into a caller-owned shm frame.
//
// Authorization is the compositor's job: the package holds no allowlist or
// session policy and reports a refusal as [ErrDenied]. Like the rest of
// neferclient, every call runs on the owner goroutine and the package returns
// errors without logging.
package capture
