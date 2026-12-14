package state

// HookStats counts live sessions of one agent type and how many of them have
// delivered Layer 1 hooks (R3-M-20 diagnostics). Sessions without hooks fall
// back to the pane heuristics, which is the usual cause of "no reminder".
type HookStats struct {
	LiveSessions      int `json:"live_sessions"`
	SessionsWithHooks int `json:"sessions_with_hooks"`
}

// HookStatsByAgent returns HookStats per agent type for the visible live sessions.
func (m *Machine) HookStatsByAgent() map[string]HookStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]HookStats{}
	for _, rec := range m.records {
		if !m.isCanonicalLiveLocked(rec) {
			continue
		}
		st := out[rec.agentType]
		st.LiveSessions++
		if rec.hasHooks {
			st.SessionsWithHooks++
		}
		out[rec.agentType] = st
	}
	return out
}
