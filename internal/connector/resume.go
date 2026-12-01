package connector

import (
	"context"
	"sync"
	"time"
)

type resumeStore struct {
	mu                      sync.Mutex
	entries                 map[string]*response
	window                  time.Duration
	perRequest, total, used int64
	closed                  bool
	active                  sync.WaitGroup
}

type response struct {
	rid                            string
	cancel                         context.CancelFunc
	changed                        chan struct{}
	buffer                         []byte
	pending                        []byte
	attached                       *attachment
	expiry                         *time.Timer
	complete, removed, unresumable bool
}

type attachment struct {
	entry  *response
	offset int64
}

func newResumeStore(window time.Duration, perRequest, total int64) *resumeStore {
	return &resumeStore{entries: make(map[string]*response), window: window, perRequest: perRequest, total: total}
}

func (s *resumeStore) begin(rid string, cancel context.CancelFunc) *attachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.entries[rid] != nil {
		return nil
	}
	entry := &response{rid: rid, cancel: cancel, changed: make(chan struct{})}
	entry.attached = &attachment{entry: entry}
	s.entries[rid] = entry
	s.active.Add(1)
	return entry.attached
}

func (s *resumeStore) attach(rid string, offset int64) *attachment {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[rid]
	if e == nil || e.unresumable || offset > int64(len(e.buffer)) {
		return nil
	}
	// A retry can arrive before the old HTTP handler observes its broken
	// connection. Retire that reader so it cannot detach the new reader.
	if e.expiry != nil {
		e.expiry.Stop()
		e.expiry = nil
	}
	e.attached = &attachment{entry: e, offset: offset}
	e.notify()
	return e.attached
}

func (s *resumeStore) detach(a *attachment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := a.entry
	if e.removed || e.attached != a {
		return
	}
	e.attached = nil
	if e.unresumable || s.window == 0 {
		s.remove(e)
		return
	}
	var expiry *time.Timer
	expiry = time.AfterFunc(s.window, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !e.removed && e.expiry == expiry {
			s.remove(e)
		}
	})
	e.expiry = expiry
	e.notify()
}

// append stores bytes for resume while they fit. If an attached response
// outgrows its buffer, continue streaming with one chunk of backpressure.
func (s *resumeStore) append(e *response, chunk []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.removed {
		return false
	}
	n := int64(len(chunk))
	if !e.unresumable && n <= s.perRequest-int64(len(e.buffer)) && n <= s.total-s.used {
		e.buffer = append(e.buffer, chunk...)
		s.used += n
		e.notify()
		return true
	}
	e.unresumable = true
	for !e.removed && e.attached != nil {
		if e.attached.offset >= int64(len(e.buffer)) && len(e.pending) == 0 {
			s.releaseBuffer(e)
			e.pending = chunk
			e.notify()
			// The producer reuses chunk on its next read.
			for !e.removed && len(e.pending) != 0 {
				s.wait(e)
			}
			return !e.removed
		}
		s.wait(e)
	}
	s.remove(e)
	return false
}

func (s *resumeStore) wait(e *response) {
	changed := e.changed
	s.mu.Unlock()
	<-changed
	s.mu.Lock()
}

func (s *resumeStore) next(a *attachment, ctx context.Context) (data []byte, done, failed bool) {
	e := a.entry
	for {
		s.mu.Lock()
		switch {
		case ctx.Err() != nil:
			s.mu.Unlock()
			return nil, false, false
		case e.removed || e.attached != a:
			s.mu.Unlock()
			return nil, false, true
		case a.offset < int64(len(e.buffer)):
			end := min(a.offset+(32<<10), int64(len(e.buffer)))
			data = e.buffer[a.offset:end]
			s.mu.Unlock()
			return data, false, false
		case len(e.pending) != 0:
			data = e.pending
			s.mu.Unlock()
			return data, false, false
		case e.complete:
			// A successful local write does not mean the relay received the
			// terminal chunk. detach keeps the response available on reattach.
			s.mu.Unlock()
			return nil, true, false
		default:
			changed := e.changed
			s.mu.Unlock()
			select {
			case <-changed:
			case <-ctx.Done():
			}
		}
	}
}

func (s *resumeStore) advance(a *attachment, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := a.entry
	if e.removed || e.attached != a {
		return
	}
	a.offset += int64(n)
	e.pending = nil
	e.notify()
}

func (s *resumeStore) complete(e *response, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.removed {
		return
	}
	if !ok {
		s.remove(e)
		return
	}
	e.complete = true
	e.notify()
}

func (s *resumeStore) cancel(rid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[rid]; e != nil {
		s.remove(e)
	}
}

func (s *resumeStore) discard(e *response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(e)
}

func (s *resumeStore) remove(e *response) {
	if e.removed {
		return
	}
	e.removed = true
	delete(s.entries, e.rid)
	if e.expiry != nil {
		e.expiry.Stop()
	}
	s.releaseBuffer(e)
	e.pending = nil
	e.cancel()
	e.notify()
}

func (s *resumeStore) releaseBuffer(e *response) {
	s.used -= int64(len(e.buffer))
	clear(e.buffer)
	e.buffer = nil
}

func (e *response) notify() {
	close(e.changed)
	e.changed = make(chan struct{})
}

func (s *resumeStore) close() {
	s.mu.Lock()
	s.closed = true
	for _, e := range s.entries {
		s.remove(e)
	}
	s.mu.Unlock()
	s.active.Wait()
}
