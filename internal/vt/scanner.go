package vt

import (
	"net/url"
	"strconv"
	"strings"
)

// EventKind identifies a semantic terminal control event detected in the PTY byte stream.
type EventKind int

const (
	EventOutput EventKind = iota
	EventPromptStart
	EventCommandStart
	EventCommandExecuted
	EventCommandFinished
	EventCWD
	EventAltScreen
	EventTitle
)

// Event represents either a slice of visible terminal output or a parsed control marker.
type Event struct {
	Kind      EventKind
	Data      []byte
	ExitCode  int
	CWD       string
	AltScreen bool
	Title     string
}

type scanState int

const (
	stateNormal scanState = iota
	stateESC
	stateOSC
	stateOSCEsc
	stateCSI
)

const (
	maxOSCLen = 8192
	maxCSILen = 128
)

// Scanner parses a streaming PTY byte feed, extracting semantic OSC 133 / OSC 7
// events (stripping them from visible output) and detecting alternate-screen
// CSI sequences (preserving them in visible output for xterm.js).
type Scanner struct {
	state scanState
	buf   []byte
	// modes holds the last-known state of tracked private ANSI modes
	// (CSI ? ... h/l). It is not part of the emitted event stream: the
	// session manager reads it to restore modes onto a fresh terminal that
	// re-attaches mid-block after a frontend reload.
	modes map[string]bool
}

// NewScanner creates a stateful VT/OSC stream scanner.
func NewScanner() *Scanner {
	return &Scanner{
		state: stateNormal,
		buf:   make([]byte, 0, 256),
		modes: make(map[string]bool),
	}
}

// Feed processes an incoming chunk of PTY bytes and returns ordered events.
func (s *Scanner) Feed(chunk []byte) []Event {
	var events []Event
	var out []byte

	flushOutput := func() {
		if len(out) > 0 {
			cp := make([]byte, len(out))
			copy(cp, out)
			events = append(events, Event{Kind: EventOutput, Data: cp})
			out = out[:0]
		}
	}

	for _, b := range chunk {
		switch s.state {
		case stateNormal:
			if b == 0x1b { // ESC
				s.state = stateESC
			} else {
				out = append(out, b)
			}

		case stateESC:
			switch b {
			case ']': // OSC start
				s.buf = s.buf[:0]
				s.state = stateOSC
			case '[': // CSI start
				s.buf = s.buf[:0]
				s.state = stateCSI
			case 0x1b:
				// Previous ESC was literal; stay in stateESC
				out = append(out, 0x1b)
			default:
				out = append(out, 0x1b, b)
				s.state = stateNormal
			}

		case stateOSC:
			switch b {
			case 0x07: // BEL terminates OSC
				s.handleOSC(s.buf, false, &out, flushOutput, &events)
				s.buf = s.buf[:0]
				s.state = stateNormal
			case 0x1b:
				s.state = stateOSCEsc
			default:
				s.buf = append(s.buf, b)
				if len(s.buf) > maxOSCLen {
					// Malformed/unterminated OSC: emit raw and recover.
					out = append(out, 0x1b, ']')
					out = append(out, s.buf...)
					s.buf = s.buf[:0]
					s.state = stateNormal
				}
			}

		case stateOSCEsc:
			if b == '\\' { // ST (ESC \) terminates OSC
				s.handleOSC(s.buf, true, &out, flushOutput, &events)
				s.buf = s.buf[:0]
				s.state = stateNormal
			} else {
				// Not ST; abort OSC and emit buffered bytes + re-evaluate byte after ESC.
				out = append(out, 0x1b, ']')
				out = append(out, s.buf...)
				s.buf = s.buf[:0]
				if b == ']' {
					s.state = stateOSC
				} else if b == '[' {
					s.state = stateCSI
				} else if b == 0x1b {
					out = append(out, 0x1b)
					s.state = stateESC
				} else {
					out = append(out, 0x1b, b)
					s.state = stateNormal
				}
			}

		case stateCSI:
			s.buf = append(s.buf, b)
			// CSI final byte is in 0x40..0x7E
			if b >= 0x40 && b <= 0x7e {
				altEv, hasAlt := detectAltScreenCSI(s.buf)
				s.recordPrivateModes(s.buf)
				if hasAlt {
					flushOutput()
				}
				// Always preserve CSI bytes so xterm.js handles cursor/alt-screen properly.
				out = append(out, 0x1b, '[')
				out = append(out, s.buf...)
				if hasAlt {
					flushOutput()
					events = append(events, altEv)
				}
				s.buf = s.buf[:0]
				s.state = stateNormal
			} else if len(s.buf) > maxCSILen {
				out = append(out, 0x1b, '[')
				out = append(out, s.buf...)
				s.buf = s.buf[:0]
				s.state = stateNormal
			}
		}
	}

	flushOutput()
	return events
}

// reattachRelevantModes lists private ANSI modes whose state a re-attached
// terminal must inherit from the previous one: alternate screen buffers,
// mouse reporting and encodings, application cursor keys, focus reporting,
// bracketed paste, and cursor visibility.
var reattachRelevantModes = map[string]struct{}{
	"1":    {}, // DECCKM application cursor keys
	"25":   {}, // DECTCEM cursor visible
	"47":   {}, // alternate screen
	"1000": {}, // mouse tracking, vt200
	"1002": {}, // mouse tracking, button-event
	"1003": {}, // mouse tracking, any-event
	"1004": {}, // focus reporting
	"1005": {}, // mouse encoding, utf8
	"1006": {}, // mouse encoding, SGR
	"1015": {}, // mouse encoding, urxvt
	"1047": {}, // alternate screen
	"1049": {}, // alternate screen + cursor save
	"2004": {}, // bracketed paste
}

// recordPrivateModes updates the tracked mode state from a completed CSI
// sequence of the form ESC [ ? p1;p2;... h/l. Modes outside the tracked set
// are ignored; their sequences still pass through to the terminal untouched.
func (s *Scanner) recordPrivateModes(seq []byte) {
	if len(seq) < 3 || seq[0] != '?' {
		return
	}
	final := seq[len(seq)-1]
	if final != 'h' && final != 'l' {
		return
	}
	set := final == 'h'
	for _, p := range strings.Split(string(seq[1:len(seq)-1]), ";") {
		if i := strings.IndexByte(p, ':'); i >= 0 {
			p = p[:i] // drop sub-parameters (e.g. 1006:2)
		}
		if _, tracked := reattachRelevantModes[p]; tracked {
			s.modes[p] = set
		}
	}
}

// Modes returns a copy of the last-known state of tracked private modes.
func (s *Scanner) Modes() map[string]bool {
	cp := make(map[string]bool, len(s.modes))
	for k, v := range s.modes {
		cp[k] = v
	}
	return cp
}

// ResetModes forgets all tracked private mode state. Called when a fresh
// terminal with default modes attaches (e.g. a new command block).
func (s *Scanner) ResetModes() {
	clear(s.modes)
}

func (s *Scanner) handleOSC(payload []byte, terminatedWithST bool, out *[]byte, flushOutput func(), events *[]Event) {
	str := string(payload)
	code, rest, ok := strings.Cut(str, ";")
	if !ok {
		*out = append(*out, 0x1b, ']')
		*out = append(*out, payload...)
		appendOSCTerminator(out, terminatedWithST)
		return
	}

	switch code {
	case "133":
		ev, valid := parseOSC133(rest)
		if valid {
			flushOutput()
			*events = append(*events, ev)
			return
		}
	case "7":
		if cwd, valid := parseOSC7(rest); valid {
			flushOutput()
			*events = append(*events, Event{Kind: EventCWD, CWD: cwd})
			return
		}
	case "0", "2":
		// Emit terminal window title event while preserving the raw OSC bytes for xterm.js.
		flushOutput()
		*events = append(*events, Event{Kind: EventTitle, Title: rest})
	}

	// Preserve non-stripped OSC sequences (e.g., OSC 0/2 title, OSC 8 hyperlinks, OSC 52).
	*out = append(*out, 0x1b, ']')
	*out = append(*out, payload...)
	appendOSCTerminator(out, terminatedWithST)
}

func appendOSCTerminator(out *[]byte, terminatedWithST bool) {
	if terminatedWithST {
		*out = append(*out, 0x1b, '\\')
	} else {
		*out = append(*out, 0x07)
	}
}

func parseOSC133(rest string) (Event, bool) {
	parts := strings.Split(rest, ";")
	if len(parts) == 0 {
		return Event{}, false
	}
	switch parts[0] {
	case "A":
		return Event{Kind: EventPromptStart}, true
	case "B":
		return Event{Kind: EventCommandStart}, true
	case "C":
		return Event{Kind: EventCommandExecuted}, true
	case "D":
		exitCode := 0
		if len(parts) >= 2 && parts[1] != "" {
			if n, err := strconv.Atoi(parts[1]); err == nil {
				exitCode = n
			}
		}
		return Event{Kind: EventCommandFinished, ExitCode: exitCode}, true
	default:
		return Event{}, false
	}
}

func parseOSC7(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "file://") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.Path == "" {
		return "", false
	}
	return u.Path, true
}

func detectAltScreenCSI(seq []byte) (Event, bool) {
	if len(seq) < 3 || seq[0] != '?' {
		return Event{}, false
	}
	final := seq[len(seq)-1]
	if final != 'h' && final != 'l' {
		return Event{}, false
	}
	params := strings.Split(string(seq[1:len(seq)-1]), ";")
	for _, p := range params {
		if p == "1049" || p == "1047" || p == "47" {
			return Event{
				Kind:      EventAltScreen,
				AltScreen: final == 'h',
			}, true
		}
	}
	return Event{}, false
}
