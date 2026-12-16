package capture

import (
	"errors"
	"fmt"
	"testing"

	"bnema.dev/neferclient"
)

func TestUnsupportedWrapsCapabilityError(t *testing.T) {
	cause := &neferclient.CapabilityError{Name: "ext_foreign_toplevel_list_v1", Cause: errors.New("global absent")}
	err := fmt.Errorf("bind: %w", unsupported(cause))

	if !errors.Is(err, ErrUnsupported) {
		t.Fatal("errors.Is(err, ErrUnsupported) = false")
	}
	var ce *neferclient.CapabilityError
	if !errors.As(err, &ce) || ce != cause {
		t.Fatalf("errors.As CapabilityError = %v", ce)
	}
	for _, other := range []error{ErrDenied, ErrGone, ErrStopped} {
		if errors.Is(err, other) {
			t.Fatalf("err matches %v", other)
		}
	}
}

func TestSentinelsDistinct(t *testing.T) {
	all := []error{ErrUnsupported, ErrDenied, ErrGone, ErrStopped}
	for i, a := range all {
		for j, b := range all {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) wrong", a, b)
			}
		}
	}
}

func TestFrameResizeKeepsCapacity(t *testing.T) {
	var f Frame
	f.Resize(4, 4, 16, 1)
	if len(f.Pix) != 64 {
		t.Fatalf("len = %d, want 64", len(f.Pix))
	}
	first := &f.Pix[0]

	f.Resize(2, 2, 8, 0)
	if len(f.Pix) != 16 || cap(f.Pix) < 64 {
		t.Fatalf("shrink: len %d cap %d", len(f.Pix), cap(f.Pix))
	}
	f.Resize(4, 4, 16, 1)
	if len(f.Pix) != 64 || &f.Pix[0] != first {
		t.Fatal("regrow within capacity reallocated")
	}
	if f.Width != 4 || f.Height != 4 || f.Stride != 16 || f.Format != 1 {
		t.Fatalf("geometry not set: %+v", f)
	}
	if n := testing.AllocsPerRun(10, func() { f.Resize(4, 4, 16, 1) }); n != 0 {
		t.Fatalf("Resize within capacity allocs = %v", n)
	}

	f.Resize(8, 8, 32, 1)
	if len(f.Pix) != 256 {
		t.Fatalf("grow: len %d", len(f.Pix))
	}
}
