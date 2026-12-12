package storage

import (
	"fmt"
	"sync"
)

var (
	registryMu sync.Mutex
	registry   = map[Engine]Driver{}
)

// Register makes d available under engine. Engine packages call it from
// init. It panics on an empty or unknown engine, a nil driver, or a second
// registration of the same engine.
func Register(engine Engine, d Driver) {
	if engine == "" {
		panic("storage: Register with an empty engine")
	}
	if !engine.known() {
		panic(fmt.Sprintf("storage: Register with unknown engine %q", string(engine)))
	}
	if d == nil {
		panic(fmt.Sprintf("storage: Register of a nil driver for engine %q", string(engine)))
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[engine]; dup {
		panic(fmt.Sprintf("storage: Register called twice for engine %q", string(engine)))
	}
	registry[engine] = d
}

// SwapDriver is a test hook that replaces (d != nil) or removes (d == nil)
// the registration for engine, without Register's panics, and returns the
// previous driver (nil when there was none). Use storagetest.Swap, which
// restores the previous registration when the test ends.
func SwapDriver(engine Engine, d Driver) Driver {
	registryMu.Lock()
	defer registryMu.Unlock()
	prev := registry[engine]
	if d == nil {
		delete(registry, engine)
	} else {
		registry[engine] = d
	}
	return prev
}

// lookup returns the driver registered for engine.
func lookup(engine Engine) (Driver, bool) {
	registryMu.Lock()
	defer registryMu.Unlock()
	d, ok := registry[engine]
	return d, ok
}
