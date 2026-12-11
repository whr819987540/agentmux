package pty

import (
	"bytes"
	"strconv"
)

const maxOSCBufferBytes = 16 * 1024

// Signal represents a detected BEL or notification OSC sequence in PTY output.
type Signal struct {
	Type string // "bell" | "osc"
	Code int    // 9, 99, 777, 7501 for "osc"
	Body string
}

type scannerState int

const (
	stateNormal scannerState = iota
	stateEsc
	stateInOSC
	stateOSCEsc
)

// OSCScanner incrementally scans terminal output chunks for standalone BEL (\x07)
// and notification OSC sequences (9, 99, 777, 7501) terminated by BEL (\x07) or ST (\x1b\\).
// Sequences may be split arbitrarily across Feed calls.
type OSCScanner struct {
	state scannerState
	buf   bytes.Buffer
}

// NewOSCScanner creates a new streaming OSC/BEL scanner.
func NewOSCScanner() *OSCScanner {
	return &OSCScanner{state: stateNormal}
}

// Feed processes a chunk of PTY output bytes and returns any detected signals in order.
func (s *OSCScanner) Feed(chunk []byte) []Signal {
	var signals []Signal

	for _, b := range chunk {
		switch s.state {
		case stateNormal:
			switch b {
			case 0x07: // Standalone BEL
				signals = append(signals, Signal{Type: "bell"})
			case 0x1b: // ESC
				s.state = stateEsc
			}

		case stateEsc:
			switch b {
			case ']': // OSC introducer: ESC ]
				s.buf.Reset()
				s.state = stateInOSC
			case 0x1b:
				// Remain in stateEsc
			case 0x07:
				signals = append(signals, Signal{Type: "bell"})
				s.state = stateNormal
			default:
				s.state = stateNormal
			}

		case stateInOSC:
			switch b {
			case 0x07: // BEL terminates OSC
				if sig, ok := parseOSCPayload(s.buf.Bytes()); ok {
					signals = append(signals, sig)
				}
				s.buf.Reset()
				s.state = stateNormal
			case 0x1b: // Potential ST (ESC \)
				s.state = stateOSCEsc
			case 0x18, 0x1a: // CAN / SUB aborts OSC
				s.buf.Reset()
				s.state = stateNormal
			default:
				if s.buf.Len() < maxOSCBufferBytes {
					s.buf.WriteByte(b)
				} else {
					// Unbounded/malformed OSC: abort cleanly
					s.buf.Reset()
					s.state = stateNormal
				}
			}

		case stateOSCEsc:
			switch b {
			case '\\': // ST (ESC \) terminates OSC
				if sig, ok := parseOSCPayload(s.buf.Bytes()); ok {
					signals = append(signals, sig)
				}
				s.buf.Reset()
				s.state = stateNormal
			case ']': // New OSC starts immediately
				s.buf.Reset()
				s.state = stateInOSC
			case 0x1b:
				// Stay in stateOSCEsc
			default:
				// Aborted previous OSC by a different ESC sequence
				s.buf.Reset()
				s.state = stateNormal
			}
		}
	}

	return signals
}

func parseOSCPayload(raw []byte) (Signal, bool) {
	if len(raw) == 0 {
		return Signal{}, false
	}

	codeBytes := raw
	var body string
	if idx := bytes.IndexByte(raw, ';'); idx >= 0 {
		codeBytes = raw[:idx]
		body = string(raw[idx+1:])
	}

	code, err := strconv.Atoi(string(codeBytes))
	if err != nil {
		return Signal{}, false
	}
	switch code {
	case 9, 99, 777, 7501:
		return Signal{
			Type: "osc",
			Code: code,
			Body: body,
		}, true
	default:
		return Signal{}, false
	}
}
