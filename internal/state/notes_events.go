package state

import "time"

// NotesUpdatedPayload is the SSE `notes_updated` event: a note was created,
// changed, deleted, re-anchored, or had its anchor backfilled. Clients reload the
// note list (and the open note when NoteID/Revision say it moved on). ClientID is
// the client that made the change, so it can skip its own echo.
type NotesUpdatedPayload struct {
	Reason    string `json:"reason"`
	NoteID    string `json:"note_id,omitempty"`
	Revision  int64  `json:"revision,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	Timestamp string `json:"timestamp"`
}

// BroadcastNotesUpdated sends a `notes_updated` event. Notes are not part of the
// projection tree, so this never triggers a tree rebuild.
func (m *Machine) BroadcastNotesUpdated(p NotesUpdatedPayload) {
	if m == nil {
		return
	}
	if p.Timestamp == "" {
		p.Timestamp = m.now().UTC().Format(time.RFC3339Nano)
	}
	m.Broadcast(SSEEvent{Event: "notes_updated", Data: p})
}
