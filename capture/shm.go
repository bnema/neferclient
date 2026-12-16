package capture

import (
	"fmt"
	"math"

	"bnema.dev/go-wayland-bindings/client/wayland"
	"golang.org/x/sys/unix"
)

// shmBuffer is one memfd-backed wl_buffer, kept across captures of the same
// geometry and format. Owner goroutine only.
type shmBuffer struct {
	data   []byte // the mapping; the compositor writes into it
	buf    *wayland.Buffer
	width  int
	height int
	format uint32
}

func (b *shmBuffer) stride() int { return b.width * 4 }

// ensure makes b a buffer of width x height pixels in format. It does
// nothing when the current buffer already matches.
func (b *shmBuffer) ensure(shm *wayland.Shm, width, height int, format uint32) error {
	if b.buf != nil && b.width == width && b.height == height && b.format == format {
		return nil
	}
	if err := b.release(); err != nil {
		return err
	}
	// The protocol carries sizes, strides and offsets as int32.
	if width <= 0 || height <= 0 || int64(width)*4 > math.MaxInt32 || int64(width)*int64(height)*4 > math.MaxInt32 {
		return fmt.Errorf("%w: buffer size %dx%d", ErrUnsupported, width, height)
	}
	size := width * height * 4
	fd, err := unix.MemfdCreate("neferclient-capture", unix.MFD_CLOEXEC)
	if err != nil {
		return fmt.Errorf("capture: memfd: %w", err)
	}
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("capture: size memfd: %w", err)
	}
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("capture: map memfd: %w", err)
	}
	// CreatePool closes fd once it is sent; the mapping outlives it. On a
	// send error the descriptor stays ours.
	pool, err := shm.CreatePool(fd, int32(size))
	if err != nil {
		_ = unix.Close(fd)
		_ = unix.Munmap(data)
		return err
	}
	buf, err := pool.CreateBuffer(0, int32(width), int32(height), int32(width*4), format)
	// The buffer keeps the memory alive on the server side, so the pool is
	// not needed any more.
	if derr := pool.Destroy(); err == nil {
		err = derr
	}
	if err != nil {
		if buf != nil {
			_ = buf.Destroy()
		}
		_ = unix.Munmap(data)
		return err
	}
	b.data, b.buf, b.width, b.height, b.format = data, buf, width, height, format
	return nil
}

// release destroys the wl_buffer and unmaps the memory.
func (b *shmBuffer) release() error {
	var err error
	if b.buf != nil {
		err = b.buf.Destroy()
		b.buf = nil
	}
	if b.data != nil {
		if e := unix.Munmap(b.data); e != nil && err == nil {
			err = e
		}
		b.data = nil
	}
	return err
}
