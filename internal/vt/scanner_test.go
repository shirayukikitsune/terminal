package vt

import (
	"bytes"
	"testing"
)

func TestScannerOSC133AndOSC7(t *testing.T) {
	sc := NewScanner()
	input := "before\x1b]133;C\x07hello world\n\x1b]133;D;42\x07\x1b]7;file://macbook/Users/test/my%20dir\x07\x1b]133;A\x1b\\after"

	events := sc.Feed([]byte(input))

	want := []Event{
		{Kind: EventOutput, Data: []byte("before")},
		{Kind: EventCommandExecuted},
		{Kind: EventOutput, Data: []byte("hello world\n")},
		{Kind: EventCommandFinished, ExitCode: 42},
		{Kind: EventCWD, CWD: "/Users/test/my dir"},
		{Kind: EventPromptStart},
		{Kind: EventOutput, Data: []byte("after")},
	}

	if len(events) != len(want) {
		t.Fatalf("got %d events, want %d: %#v", len(events), len(want), events)
	}
	for i := range want {
		if events[i].Kind != want[i].Kind {
			t.Fatalf("event[%d] kind=%v, want %v", i, events[i].Kind, want[i].Kind)
		}
		if !bytes.Equal(events[i].Data, want[i].Data) {
			t.Fatalf("event[%d] data=%q, want %q", i, events[i].Data, want[i].Data)
		}
		if events[i].ExitCode != want[i].ExitCode {
			t.Fatalf("event[%d] exitCode=%d, want %d", i, events[i].ExitCode, want[i].ExitCode)
		}
		if events[i].CWD != want[i].CWD {
			t.Fatalf("event[%d] cwd=%q, want %q", i, events[i].CWD, want[i].CWD)
		}
	}
}

func TestScannerSplitByteByByte(t *testing.T) {
	sc := NewScanner()
	input := []byte("hi\x1b]133;C\x07\x1b[32mgreen\x1b[0m\x1b[?1049hvim\x1b[?1049l\x1b]133;D;0\x1b\\")

	var all []Event
	for i := range input {
		all = append(all, sc.Feed(input[i:i+1])...)
	}

	var sawC, sawAltOn, sawAltOff, sawD bool
	var out bytes.Buffer
	for _, ev := range all {
		switch ev.Kind {
		case EventOutput:
			out.Write(ev.Data)
		case EventCommandExecuted:
			sawC = true
		case EventAltScreen:
			if ev.AltScreen {
				sawAltOn = true
			} else {
				sawAltOff = true
			}
		case EventCommandFinished:
			sawD = true
			if ev.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d", ev.ExitCode)
			}
		}
	}

	if !sawC || !sawAltOn || !sawAltOff || !sawD {
		t.Fatalf("missing events: C=%v altOn=%v altOff=%v D=%v", sawC, sawAltOn, sawAltOff, sawD)
	}
	wantOut := "hi\x1b[32mgreen\x1b[0m\x1b[?1049hvim\x1b[?1049l"
	if out.String() != wantOut {
		t.Fatalf("output=%q, want %q", out.String(), wantOut)
	}
}

func TestScannerPreservesOtherOSC(t *testing.T) {
	sc := NewScanner()
	input := []byte("\x1b]8;;https://example.com\x07link\x1b]8;;\x07")
	events := sc.Feed(input)

	var out bytes.Buffer
	for _, ev := range events {
		if ev.Kind == EventOutput {
			out.Write(ev.Data)
		}
	}
	if out.String() != string(input) {
		t.Fatalf("output=%q, want %q", out.String(), string(input))
	}
}

func TestScannerOSC0AndOSC2Title(t *testing.T) {
	sc := NewScanner()
	input := []byte("pre\x1b]0;OC | My Session\x07mid\x1b]2;Second Title\x1b\\post")
	events := sc.Feed(input)

	var titles []string
	var out bytes.Buffer
	for _, ev := range events {
		switch ev.Kind {
		case EventTitle:
			titles = append(titles, ev.Title)
		case EventOutput:
			out.Write(ev.Data)
		}
	}

	if len(titles) != 2 || titles[0] != "OC | My Session" || titles[1] != "Second Title" {
		t.Fatalf("titles=%#v, want [OC | My Session, Second Title]", titles)
	}
	if out.String() != string(input) {
		t.Fatalf("output=%q, want raw bytes preserved %q", out.String(), string(input))
	}
}
