package state

import "time"

// FoldersUpdatedPayload is the SSE `folders_updated` event: a folder was created,
// renamed, recolored, moved, reordered, deleted, or a session's folder assignment
// changed. Clients reload the folder snapshot. ClientID is the client that made the
// change, so it can avoid redundant echoes if desired.
type FoldersUpdatedPayload struct {
	Reason    string `json:"reason"`
	FolderID  string `json:"folder_id,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	Timestamp string `json:"timestamp"`
}

// BroadcastFoldersUpdated sends a `folders_updated` event without forcing a tree rebuild.
func (m *Machine) BroadcastFoldersUpdated(p FoldersUpdatedPayload) {
	if m == nil {
		return
	}
	if p.Timestamp == "" {
		p.Timestamp = m.now().UTC().Format(time.RFC3339Nano)
	}
	m.Broadcast(SSEEvent{Event: "folders_updated", Data: p})
}
