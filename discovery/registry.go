package discovery

import "sync"

// Registry is the replaceable provider set. Registration order is the default
// plan order, so previews and runs stay deterministic across restarts.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	order     []string
}

func NewRegistry(providers ...Provider) *Registry {
	registry := &Registry{providers: map[string]Provider{}}
	for _, provider := range providers {
		registry.Register(provider)
	}
	return registry
}

func (r *Registry) Register(provider Provider) {
	if r == nil || provider == nil {
		return
	}
	key := provider.Describe().Key
	if key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providers == nil {
		r.providers = map[string]Provider{}
	}
	if _, exists := r.providers[key]; !exists {
		r.order = append(r.order, key)
	}
	r.providers[key] = provider
}

func (r *Registry) Provider(key string) (Provider, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	provider, ok := r.providers[key]
	return provider, ok
}

func (r *Registry) Keys() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// DefaultKeys is the implicit plan order: registered providers except the
// ones that opted out of default exposure. An explicit request may still name
// an opt-in provider. A registry with no default providers plans nothing until
// the caller chooses one.
//
// The provider set is snapshotted under the read lock and Describe is called
// after the lock is released: Describe may run host credential lookups, and
// holding the lock across it would stall registration writers and deadlock
// if a host callback re-entered the registry. Providers registered by such
// a callback during the calls below are not part of the snapshot.
func (r *Registry) DefaultKeys() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	type entry struct {
		key      string
		provider Provider
	}
	snapshot := make([]entry, 0, len(r.order))
	for _, key := range r.order {
		snapshot = append(snapshot, entry{key: key, provider: r.providers[key]})
	}
	r.mu.RUnlock()
	keys := make([]string, 0, len(snapshot))
	for _, entry := range snapshot {
		if entry.provider.Describe().OptIn {
			continue
		}
		keys = append(keys, entry.key)
	}
	return keys
}

// Descriptors reports every registered provider, including disabled ones, so
// callers can show what is configured without attempting a request. As in
// DefaultKeys, providers are snapshotted under the read lock and Describe
// runs after it is released, so host credential lookups cannot stall or
// re-enter against the registry lock.
func (r *Registry) Descriptors() []Descriptor {
	if r == nil {
		return []Descriptor{}
	}
	r.mu.RLock()
	providers := make([]Provider, 0, len(r.order))
	for _, key := range r.order {
		providers = append(providers, r.providers[key])
	}
	r.mu.RUnlock()
	out := make([]Descriptor, 0, len(providers))
	for _, provider := range providers {
		out = append(out, provider.Describe())
	}
	return out
}
