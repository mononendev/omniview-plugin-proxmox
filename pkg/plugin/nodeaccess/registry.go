package nodeaccess

import "sync"

// registry maps a started connection's ID to its manager. A connection's
// OnStart registers one and its OnStop unregisters it; handlers only look
// one up, so a handler that runs after the stop finds none and never builds
// a new one.
var registry = struct {
	sync.Mutex
	m map[string]*Manager
}{m: map[string]*Manager{}}

// Register makes m the manager of connection. A manager it replaces, left by
// a start whose stop has not run yet, is closed.
func Register(connection string, m *Manager) {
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
func Unregister(connection string, m *Manager) {
	registry.Lock()
	if registry.m[connection] == m {
		delete(registry.m, connection)
	}
	registry.Unlock()
	m.Close()
}

// Lookup returns the manager of a started connection.
func Lookup(connection string) (*Manager, bool) {
	registry.Lock()
	defer registry.Unlock()
	m, ok := registry.m[connection]
	return m, ok
}

// CloseAll closes every manager, as the plugin exits.
func CloseAll() {
	registry.Lock()
	all := make([]*Manager, 0, len(registry.m))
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
