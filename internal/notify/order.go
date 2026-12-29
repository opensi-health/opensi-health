package notify

import (
	"sync"
	"sync/atomic"
)

// abreast calls do for each of n, a few at a time, and returns when all have
// been called.
func abreast(n int, do func(int)) {
	var wg sync.WaitGroup

	slots := make(chan struct{}, workers)

	for i := range n {
		slots <- struct{}{}

		wg.Go(func() {
			defer func() { <-slots }()

			do(i)
		})
	}

	wg.Wait()
}

// onLine names what one channel is told about one service's incidents.
type onLine struct{ channel, service uint64 }

// sending is one claimed alert on such a line. It is sent after the one before
// it, by whoever first has a slot for it: a later alert sends the one still
// waiting ahead of it itself, so it waits for no other channel's sends.
type sending struct {
	before atomic.Pointer[sending]
	taken  atomic.Bool
	done   chan struct{}
	send   func()
}

func newSending(send func()) *sending { return &sending{done: make(chan struct{}), send: send} }

// run returns when it has been sent, after those before it. It sends in one of
// the caller's slots, and waiting for another to send takes none.
func (s *sending) run(slots chan struct{}) {
	if before := s.before.Load(); before != nil {
		before.run(slots)
		s.before.Store(nil)
	}

	select {
	case <-s.done:
		return
	case slots <- struct{}{}:
	}

	// Taken only with a slot in hand: one waiting for a slot holds up nobody.
	if !s.taken.CompareAndSwap(false, true) {
		<-slots
		<-s.done

		return
	}

	defer func() {
		<-slots
		close(s.done)
	}()

	s.send()
	s.send = nil
}

// lines holds the latest alert of each line that has one under way.
type lines struct {
	mu   sync.Mutex
	last map[onLine]*sending
}

func (l *lines) add(k onLine, send func()) *sending {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.last == nil {
		l.last = map[onLine]*sending{}
	}

	s := newSending(send)
	s.before.Store(l.last[k])
	l.last[k] = s

	return s
}

// sent forgets a line once its latest alert has gone.
func (l *lines) sent(k onLine, s *sending) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.last[k] == s {
		delete(l.last, k)
	}
}
