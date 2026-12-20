package neferclient

import (
	"sync"

	"golang.org/x/sys/unix"
)

const (
	ringSize   = 256 // events queued between the reader and Dispatch
	maxNameLen = 64  // longest output name kept; longer names are truncated
)

type eventKind uint8

const (
	evGlobal            eventKind = iota + 1 // registry global (wl_output only): global, version
	evXdgOutputManager                       // registry global (zxdg_output_manager_v1): global, version
	evGlobalRemove                           // registry global_remove: global
	evOutputName                             // name, global
	evOutputScale                            // a = factor, global
	evOutputMode                             // flags, a = width, b = height, global
	evOutputLogicalSize                      // a = width, b = height, global
	evOutputDone                             // global
	evFDReady                                // fd, id = tag (epoll data)

	// Surface events. id is the wl_surface object id (SurfaceID).
	evPing               // serial (xdg_wm_base)
	evXdgToplevel        // id, a = width, b = height (before the matching evXdgConfigure)
	evXdgConfigure       // id, serial
	evLayerConfigure     // id, serial, a = width, b = height
	evLockConfigure      // id, serial, a = width, b = height
	evClosed             // id
	evFrame              // id
	evPreferredScale     // id, a = fractional scale in 120ths
	evBufferScale        // id, a = integer factor
	evFeedbackTable      // id, fd = owned descriptor, flags = size
	evFeedbackMainDevice // id, dev
	evFeedbackFormats    // id, name = one chunk of tranche format indices
	evFeedbackDone       // id
	evLocked             // id = lock generation
	evLockFinished       // id = lock generation
	evPopupConfigure     // id, a = width, b = height (before the matching evXdgConfigure)
	evPopupDone          // id
	evBadEvent           // id, a = badEvent code: the reader met a malformed event

	// Seat events (kind >= evSeatCaps). Pointer and keyboard events carry the
	// generation of the wl_pointer/wl_keyboard in version, so events of a
	// released device that are still queued are ignored. global is a wl_surface
	// object id where a surface is named.
	evSeatCaps    // a = capabilities
	evSeatBad     // a = bad code: a seat device event was malformed
	evPtrEnter    // global = surface, serial, a, b = fixed x, y
	evPtrLeave    // global = surface
	evPtrMotion   // id = time, a, b = fixed x, y
	evPtrButton   // id = time, serial, flags = button, a = state
	evPtrAxis     // id = time, a, b = fixed dx, dy, dev = value120 x | y<<32, flags = source+1 | axStop*
	evKbKeymap    // fd = owned descriptor, flags = size, a = format
	evKbEnter     // global = surface, serial
	evKbLeave     // global = surface
	evKbKey       // serial, flags = evdev code, a = state
	evKbModifiers // flags = depressed, dev = latched | locked<<32, a = group
	evKbRepeat    // a = rate, b = delay

	// Data device events carry the wl_data_device generation in version. id
	// is a wl_data_offer object id, 0 for none.
	evDataOffer     // id: a new offer waits in Seat.clip.in
	evDataMime      // id, flags = textMimes bit of one offered type
	evDataSelection // id (0: the selection was cleared)
	evDndEnter      // id
	evDndEnd        // leave or drop

	// Data source events carry the source generation in version.
	evSourceSend      // fd = owned descriptor to write the text to
	evSourceCancelled //
	evClipCancel      // id = tag of the clipboard read whose context is done
)

// evPtrAxis flags: the low byte is AxisSource, then the per-axis stops.
const (
	axSourceMask = 0xff
	axStopX      = 1 << 8
	axStopY      = 1 << 9
)

// event is the only thing the reader and the epoll goroutine hand to the
// owner. It holds no pointers except through fixed storage, so queuing one
// never allocates.
type event struct {
	kind    eventKind
	nameLen uint8
	global  uint32
	version uint32
	flags   uint32
	id      uint32 // wl_surface object id for surface events; timestamp for evPtrMotion, evPtrButton, evPtrAxis
	serial  uint32
	fd      int32 // epoll data, or a received descriptor owned by the event
	a, b    int32
	dev     uint64
	name    [maxNameLen]byte
}

// hasFD reports whether the event owns a received descriptor that must be
// closed if the event is dropped.
func (e *event) hasFD() bool {
	return (e.kind == evFeedbackTable || e.kind == evKbKeymap || e.kind == evSourceSend) && e.fd >= 0
}

func (e *event) closeFD() {
	if e.hasFD() {
		_ = unix.Close(int(e.fd))
		e.fd = -1
	}
}

func (e *event) setBytes(b []byte) {
	e.nameLen = uint8(copy(e.name[:], b))
}

func (e *event) setName(s string) {
	e.nameLen = uint8(copy(e.name[:], s))
}

func (e *event) nameBytes() []byte { return e.name[:e.nameLen] }

// queue is the bounded hand-off between producers (the reader goroutine, the
// epoll goroutine and clipboard read-cancel callbacks, which post fd-less
// events only) and the owner goroutine, plus the reader pause gate.
//
// A producer facing a full ring waits on cond; Dispatch releases it as it
// drains. A pause request also releases it: while pausing, producers park
// events in held instead of waiting, so neither side can block on the other.
// Parked events are re-posted, in order, by the reader once it resumes.
type queue struct {
	mu   sync.Mutex
	cond sync.Cond // L = &mu; one cond for every state change, all are rare

	ring [ringSize]event
	head int
	n    int

	pausing      bool
	readerParked bool
	readerExit   bool
	stopped      bool
	held         []event
	spare        []event // capacity reused by the next held generation
	fatal        error

	wake chan struct{}
}

func newQueue(pausing bool) *queue {
	q := &queue{pausing: pausing, wake: make(chan struct{}, 1)}
	q.cond.L = &q.mu
	return q
}

func (q *queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// post queues ev. It blocks while the ring is full and not pausing.
func (q *queue) post(ev *event) {
	q.mu.Lock()
	for {
		switch {
		case q.stopped:
			q.mu.Unlock()
			ev.closeFD()
			return
		case q.pausing:
			q.held = append(q.held, *ev)
			q.mu.Unlock()
			return
		case q.n < ringSize:
			q.ring[(q.head+q.n)%ringSize] = *ev
			q.n++
			q.mu.Unlock()
			q.signal()
			return
		}
		q.cond.Wait()
	}
}

// pop moves the oldest queued event into ev.
func (q *queue) pop(ev *event) bool {
	q.mu.Lock()
	if q.n == 0 {
		q.mu.Unlock()
		return false
	}
	*ev = q.ring[q.head]
	q.ring[q.head] = event{} // ownership of a carried descriptor moved to ev; leave no key data behind
	q.head = (q.head + 1) % ringSize
	full := q.n == ringSize
	q.n--
	if full {
		q.cond.Broadcast()
	}
	q.mu.Unlock()
	return true
}

// setFatal records the first transport failure; Dispatch returns it once the
// events queued before it are drained.
func (q *queue) setFatal(err error) {
	q.mu.Lock()
	if q.fatal == nil && !q.stopped {
		q.fatal = err
	}
	q.mu.Unlock()
	q.signal()
}

func (q *queue) fatalErr() error {
	q.mu.Lock()
	err := q.fatal
	q.mu.Unlock()
	return err
}

func (q *queue) isStopped() bool {
	q.mu.Lock()
	s := q.stopped
	q.mu.Unlock()
	return s
}

func (q *queue) stop() {
	q.mu.Lock()
	q.stopped = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// setPausing starts or ends a pause.
func (q *queue) setPausing(v bool) {
	q.mu.Lock()
	q.pausing = v
	q.cond.Broadcast()
	q.mu.Unlock()
}

// endPause ends a pause started by setPausing(true). Events producers parked
// meanwhile are moved into the ring, in order, as far as it has room, so that
// everything handled during the pause is visible to the next Dispatch. The
// remainder stays at the front of held; the reader re-posts it when it resumes.
func (q *queue) endPause() {
	q.mu.Lock()
	m := min(len(q.held), ringSize-q.n)
	for i := range m {
		q.ring[(q.head+q.n)%ringSize] = q.held[i]
		q.n++
	}
	if m > 0 {
		q.held = q.held[:copy(q.held, q.held[m:])]
	}
	q.pausing = false
	q.cond.Broadcast()
	q.mu.Unlock()
	if m > 0 {
		q.signal()
	}
}

// awaitParked blocks until the reader is parked or gone.
func (q *queue) awaitParked() {
	q.mu.Lock()
	for !q.readerParked && !q.readerExit {
		q.cond.Wait()
	}
	q.mu.Unlock()
}

// gate runs on the reader goroutine before every read. It parks the reader
// while a pause is requested and re-posts what producers parked meanwhile.
// It reports false when the connection is closing.
func (q *queue) gate() bool {
	q.mu.Lock()
	for q.pausing && !q.stopped {
		if !q.readerParked {
			q.readerParked = true
			q.cond.Broadcast()
		}
		q.cond.Wait()
	}
	wasParked := q.readerParked
	q.readerParked = false
	stopped := q.stopped
	q.mu.Unlock()
	if stopped {
		return false
	}
	if wasParked {
		q.flushHeld()
	}
	return true
}

func (q *queue) flushHeld() {
	q.mu.Lock()
	held := q.held
	q.held = q.spare[:0]
	q.mu.Unlock()
	for i := range held {
		q.post(&held[i])
	}
	q.mu.Lock()
	q.spare = held[:0]
	q.mu.Unlock()
}

// takeHeld returns and clears the parked events. Only valid while no reader
// runs (during setup).
func (q *queue) takeHeld() []event {
	q.mu.Lock()
	held := q.held
	q.held = nil
	q.mu.Unlock()
	return held
}

// hasLocked reports whether an evLocked for lock generation gen is queued or
// parked.
func (q *queue) hasLocked(gen uint32) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.n {
		if e := &q.ring[(q.head+i)%ringSize]; e.kind == evLocked && e.id == gen {
			return true
		}
	}
	for i := range q.held {
		if q.held[i].kind == evLocked && q.held[i].id == gen {
			return true
		}
	}
	return false
}

// closeFDs closes the descriptors owned by events nobody will drain. Only
// valid once the reader and epoll goroutines have stopped; read-cancel
// callbacks post no descriptors, and post drops events after stop.
func (q *queue) closeFDs() {
	q.mu.Lock()
	for i := range q.n {
		q.ring[(q.head+i)%ringSize].closeFD()
	}
	for i := range q.held {
		q.held[i].closeFD()
	}
	q.mu.Unlock()
}

// length reports how many events are queued.
func (q *queue) length() int {
	q.mu.Lock()
	n := q.n
	q.mu.Unlock()
	return n
}

// pending reports whether events are queued.
func (q *queue) pending() bool {
	q.mu.Lock()
	n := q.n
	q.mu.Unlock()
	return n > 0
}

func (q *queue) readerDone() {
	q.mu.Lock()
	q.readerExit = true
	q.cond.Broadcast()
	q.mu.Unlock()
}
