//go:build darwin

package hostdesktop

import "sync"

// CFHash is only a lookup hint. Keep the actual AX objects in the adapter
// and put only opaque, never-reused serial numbers in observation locators.
// The gate serializes queries. The mutex protects CF lifetimes when forced
// teardown overlaps the last provider call.
type strictAXPins struct {
	mu     sync.Mutex
	api    *darwinAPI
	refs   map[uint64]uintptr
	next   uint64
	closed bool
}

// Passing a previous serial keeps only the latest focus or hit-test object.
func (p *strictAXPins) pin(api *darwinAPI, node uintptr, previous uint64) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || node == 0 {
		return 0
	}
	if old := p.refs[previous]; old != 0 {
		if api.CFEqual(old, node) {
			return previous
		}
		api.CFRelease(old)
		delete(p.refs, previous)
	}
	if p.refs == nil {
		p.api, p.refs = api, make(map[uint64]uintptr)
	}
	p.next++
	p.refs[p.next] = api.CFRetain(node)
	return p.next
}

func (p *strictAXPins) matches(serial uint64, node uintptr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	original := p.refs[serial]
	return original != 0 && p.api.CFEqual(original, node)
}

func (p *strictAXPins) clear(closing bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = p.closed || closing
	for _, node := range p.refs {
		p.api.CFRelease(node)
	}
	p.refs = nil
}
