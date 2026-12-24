package state

// LiveSynced reports whether the machine has seen a scan of the live tmux sessions
// since it started. Until then SnapshotStates knows only what hooks reported and the
// persisted states of the previous run, not which sessions exist.
func (m *Machine) LiveSynced() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.hasSyncedLive
}
