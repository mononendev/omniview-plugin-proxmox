package nodeaccess

import "sync"

// registry maps a started connection's ID to its access. A connection's
// OnStart registers one and its OnStop unregisters it; handlers only look
// one up, so a handler that runs after the stop finds none and never builds
// a new one.
var registry = struct {
	sync.Mutex
	m map[string]*Access
}{m: map[string]*Access{}}

// Register makes m the access of connection. An access it replaces, left by
// a start whose stop has not run yet, is closed.
func Register(connection string, m *Access) {
	registry.Lock()
	old := registry.m[connection]
	registry.m[connection] = m
	registry.Unlock()
	if old != nil && old != m {
		old.Close()
	}
}

// Unregister closes m and forgets it, unless a later start already
// replaced it.
func Unregister(connection string, m *Access) {
	registry.Lock()
	if registry.m[connection] == m {
		delete(registry.m, connection)
	}
	registry.Unlock()
	m.Close()
}

// Lookup returns the access of a started connection.
func Lookup(connection string) (*Access, bool) {
	registry.Lock()
	defer registry.Unlock()
	m, ok := registry.m[connection]
	return m, ok
}

// CloseAll closes every access, as the plugin exits.
func CloseAll() {
	registry.Lock()
	all := make([]*Access, 0, len(registry.m))
	for id, m := range registry.m {
		all = append(all, m)
		delete(registry.m, id)
	}
	registry.Unlock()
	var wg sync.WaitGroup
	for _, m := range all {
		wg.Go(m.Close)
	}
	wg.Wait()
}
