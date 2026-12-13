package pty

import (
	"bytes"
	"strconv"
	"strings"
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
	stateOSCDiscard
	stateOSCDiscardEsc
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
					// Oversized OSC payload (e.g. large OSC 52 clipboard): discard all
					// remaining bytes until the matching BEL/ST terminator so its
					// terminating BEL is never emitted as a standalone bell.
					s.buf.Reset()
					s.state = stateOSCDiscard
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

		case stateOSCDiscard:
			switch b {
			case 0x07: // BEL terminates the discarded oversized OSC (no bell emitted)
				s.state = stateNormal
			case 0x1b: // Potential ST (ESC \) or new OSC (ESC ])
				s.state = stateOSCDiscardEsc
			case 0x18, 0x1a: // CAN / SUB aborts discarded OSC
				s.state = stateNormal
			}

		case stateOSCDiscardEsc:
			switch b {
			case '\\': // ST (ESC \) terminates the discarded oversized OSC
				s.state = stateNormal
			case ']': // New OSC starts immediately
				s.buf.Reset()
				s.state = stateInOSC
			case 0x1b:
				// Stay in stateOSCDiscardEsc
			default:
				// Aborted discarded OSC by a different ESC sequence
				s.state = stateNormal
			}
		}
	}

	return signals
}

func isIgnoredOSC9Body(body string) bool {
	// Filter ConEmu / Windows Terminal non-notification OSC 9 subcommands:
	// - OSC 9;4[;state[;progress]] (progress bar)
	// - OSC 9;9[;cwd] (current working directory / shell integration)
	return body == "4" || strings.HasPrefix(body, "4;") ||
		body == "9" || strings.HasPrefix(body, "9;")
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
	case 9:
		if isIgnoredOSC9Body(body) {
			return Signal{}, false
		}
		return Signal{
			Type: "osc",
			Code: code,
			Body: body,
		}, true
	case 99, 777, 7501:
		return Signal{
			Type: "osc",
			Code: code,
			Body: body,
		}, true
	default:
		return Signal{}, false
	}
}
