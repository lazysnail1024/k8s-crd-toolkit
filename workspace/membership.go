package workspace

import "sync"

type (
	Membership struct {
		mu      sync.RWMutex
		current *membershipPass
	}
	membershipPass struct {
		owner            *Membership
		active, complete bool
	}
	ScanPass    struct{ state *membershipPass }
	Observation struct{ state *membershipPass }
)

func (m *Membership) Start() ScanPass {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.current = &membershipPass{owner: m, active: true}
	return ScanPass{m.current}
}
func (m *Membership) Observe() Observation {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return Observation{m.current}
}
func (m *Membership) Seen(o Observation) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current != nil && o.state == m.current
}
func (m *Membership) Finish(pass ScanPass, complete bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pass.state == nil || m.current != pass.state || !pass.state.active {
		return false
	}
	pass.state.active, pass.state.complete = false, complete
	return complete
}
func (pass ScanPass) Missing(observed Observation) bool {
	if pass.state == nil {
		return false
	}
	m := pass.state.owner
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current == pass.state && !pass.state.active && pass.state.complete && observed.state != pass.state
}
