package capture

import (
	"bnema.dev/go-wayland-bindings/client/extimagecapturesource"
	"bnema.dev/go-wayland-bindings/client/wayland"
)

// toplevelList is the part of ext_foreign_toplevel_list_v1 the Lister sends
// requests through. The generated binding proxy satisfies it.
type toplevelList interface {
	Stop() error
	Destroy() error
}

// outputSourceManager is the output source request surface used by capture.
type outputSourceManager interface {
	CreateSource(*wayland.Output) (*extimagecapturesource.ExtImageCaptureSource, error)
	Destroy() error
}
