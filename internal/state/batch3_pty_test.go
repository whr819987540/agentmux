package state

import (
	"context"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
)

func setupWaitingHookedSession(t *testing.T, nowFn func() time.Time) *Machine {
	t.Helper()
	m := NewMachine(nil)
	if nowFn != nil {
		m.SetNowFunc(nowFn)
	}
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:l04",
		TmuxSessionID: "$40",
		TmuxCreatedAt: 1700000040,
		AVSessionID:   "antigravity-cli:l04",
		AgentType:     "agy",
		ProfileID:     "agy",
	}})
	if err := m.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:l04",
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Confirm?",
	}); err != nil {
		t.Fatal(err)
	}
	if st := m.GetNodeState("av:antigravity-cli:l04", "$40", "antigravity-cli:l04", "agy"); st.State != StateWaitingInput {
		t.Fatalf("setup state = %+v, want waiting_input", st)
	}
	return m
}

func TestHandlePTYInput_BracketedPasteSingleAndMultiChunk(t *testing.T) {
	now := time.Unix(1700004000, 0).UTC()
	m := setupWaitingHookedSession(t, func() time.Time { return now })

	// 1. Single-chunk multiline bracketed paste must keep waiting_input.
	m.HandlePTYInput("$40", []byte("\x1b[200~line1\nline2\r\nline3\x1b[201~"))
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
		t.Fatalf("single-chunk bracketed paste cleared waiting_input: %+v", st)
	}

	// 2. Multi-chunk bracketed paste (matching H-03 chunked WS frames) must keep waiting_input.
	m.HandlePTYInput("$40", []byte("\x1b[200~chunk1"))
	now = now.Add(50 * time.Millisecond)
	m.HandlePTYInput("$40", []byte("\nchunk2\r"))
	now = now.Add(50 * time.Millisecond)
	m.HandlePTYInput("$40", []byte("chunk3\x1b[201~"))
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
		t.Fatalf("multi-chunk bracketed paste cleared waiting_input: %+v", st)
	}

	// 3. Subsequent Enter outside bracketed paste transitions waiting_input -> working.
	now = now.Add(50 * time.Millisecond)
	m.HandlePTYInput("$40", []byte("\r"))
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
		t.Fatalf("subsequent Enter after paste = %+v, want working", st)
	}
}

func TestHandlePTYInput_BracketedPasteFollowedByEnterInSameChunk(t *testing.T) {
	m := setupWaitingHookedSession(t, nil)

	m.HandlePTYInput("$40", []byte("\x1b[200~line1\nline2\x1b[201~\r"))
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
		t.Fatalf("paste followed by Enter in same chunk = %+v, want working", st)
	}

	// Back-to-back pastes with Enter before paste also transitions and leaves paste closed.
	m2 := setupWaitingHookedSession(t, nil)
	m2.HandlePTYInput("$40", []byte("\r\x1b[200~a\nb\x1b[201~"))
	if st := m2.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
		t.Fatalf("Enter before paste = %+v, want working", st)
	}
}

func TestHandlePTYInput_SplitBracketedPasteMarkersAtEveryBoundary(t *testing.T) {
	start := bracketedPasteStart
	end := bracketedPasteEnd

	// Test every split offset for start marker and end marker.
	for splitStart := 1; splitStart < len(start); splitStart++ {
		for splitEnd := 1; splitEnd < len(end); splitEnd++ {
			m := setupWaitingHookedSession(t, nil)

			m.HandlePTYInput("$40", []byte("pre"+start[:splitStart]))
			m.HandlePTYInput("$40", []byte(start[splitStart:]+"line1\nline2\r"+end[:splitEnd]))
			m.HandlePTYInput("$40", []byte(end[splitEnd:]))

			if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
				t.Fatalf("split(%d,%d): bracketed paste cleared waiting_input: %+v", splitStart, splitEnd, st)
			}

			// Next chunk Enter must work.
			m.HandlePTYInput("$40", []byte("\r"))
			if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
				t.Fatalf("split(%d,%d): Enter after split end marker failed: %+v", splitStart, splitEnd, st)
			}
		}
	}

	// Byte-by-byte streaming of false partial prefixes + real paste + trailing Enter.
	m := setupWaitingHookedSession(t, nil)
	pasteStream := []byte("\x1b[20" + start + "line1\n\x1b[20" + end)
	for i := 0; i < len(pasteStream); i++ {
		m.HandlePTYInput("$40", pasteStream[i:i+1])
	}
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
		t.Fatalf("byte-by-byte paste cleared waiting_input: %+v", st)
	}
	// Partial ESC prefix followed by Enter outside paste must submit.
	m.HandlePTYInput("$40", []byte("\x1b[20\r"))
	if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
		t.Fatalf("partial prefix followed by Enter = %+v, want working", st)
	}
}

func TestHandlePTYInput_StuckPasteSafetyGuards(t *testing.T) {
	t.Run("Ctrl+C resets unterminated paste state", func(t *testing.T) {
		now := time.Unix(1700005000, 0).UTC()
		m := setupWaitingHookedSession(t, func() time.Time { return now })

		m.HandlePTYInput("$40", []byte("\x1b[200~unterminated\nline2"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
			t.Fatalf("unterminated paste unexpectedly cleared waiting_input: %+v", st)
		}

		// Ctrl+C resets stuck paste state without submitting.
		m.HandlePTYInput("$40", []byte{0x03})
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
			t.Fatalf("Ctrl+C alone should not submit: %+v", st)
		}

		// Subsequent Enter works immediately.
		m.HandlePTYInput("$40", []byte("\r"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
			t.Fatalf("Enter after Ctrl+C reset = %+v, want working", st)
		}
	})

	t.Run("idle timeout resets unterminated paste state", func(t *testing.T) {
		now := time.Unix(1700006000, 0).UTC()
		m := setupWaitingHookedSession(t, func() time.Time { return now })

		m.HandlePTYInput("$40", []byte("\x1b[200~dropped client mid paste\n"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWaitingInput {
			t.Fatalf("unexpected state: %+v", st)
		}

		// Advance past idle timeout; next Enter recovers automatically.
		now = now.Add(bracketedPasteIdleTimeout + time.Second)
		m.HandlePTYInput("$40", []byte("\r"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
			t.Fatalf("Enter after idle timeout = %+v, want working", st)
		}
	})

	t.Run("max paste duration resets continuously-fed stuck paste", func(t *testing.T) {
		now := time.Unix(1700007000, 0).UTC()
		m := setupWaitingHookedSession(t, func() time.Time { return now })

		m.HandlePTYInput("$40", []byte("\x1b[200~stuck"))
		for elapsed := 2 * time.Second; elapsed <= bracketedPasteMaxDuration; elapsed += 2 * time.Second {
			now = now.Add(2 * time.Second)
			m.HandlePTYInput("$40", []byte("x"))
		}
		now = now.Add(2 * time.Second)
		m.HandlePTYInput("$40", []byte("\r"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
			t.Fatalf("Enter after max paste duration = %+v, want working", st)
		}
	})

	t.Run("ResetPTYInput immediately clears mid-paste state on disconnect", func(t *testing.T) {
		now := time.Unix(1700008000, 0).UTC()
		m := setupWaitingHookedSession(t, func() time.Time { return now })

		m.HandlePTYInput("$40", []byte("\x1b[200~dropped\n"))
		m.ResetPTYInput("$40")

		now = now.Add(100 * time.Millisecond)
		m.HandlePTYInput("$40", []byte("\r"))
		if st := m.GetNodeState("", "$40", "", "agy"); st.State != StateWorking {
			t.Fatalf("Enter after ResetPTYInput = %+v, want working", st)
		}
	})
}

func TestHandlePTYInput_DoneStateAlsoRespectsBracketedPaste(t *testing.T) {
	m := NewMachine(nil)
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:done-paste",
		TmuxSessionID: "$41",
		TmuxCreatedAt: 1700000041,
		AVSessionID:   "antigravity-cli:done-paste",
		AgentType:     "agy",
	}})
	_ = m.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:done-paste",
		EventName:   "stop",
	})
	if st := m.GetNodeState("", "$41", "", "agy"); st.State != StateDone {
		t.Fatalf("setup state = %+v, want done", st)
	}

	m.HandlePTYInput("$41", []byte("\x1b[200~multiline\npaste\x1b[201~"))
	if st := m.GetNodeState("", "$41", "", "agy"); st.State != StateDone {
		t.Fatalf("bracketed paste cleared done: %+v", st)
	}

	m.HandlePTYInput("$41", []byte("\r"))
	if st := m.GetNodeState("", "$41", "", "agy"); st.State != StateIdle {
		t.Fatalf("Enter after paste on done = %+v, want idle", st)
	}
}
