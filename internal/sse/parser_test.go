package sse

import (
	"io"
	"strings"
	"testing"
)

func TestParseBasic(t *testing.T) {
	body := "data: {\"a\":1}\n\ndata: [DONE]\n\n"
	events, err := ParseAll(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 events, got %d: %+v", len(events), events)
	}
	if string(events[0].Data) != `{"a":1}` {
		t.Fatalf("unexpected data: %q", events[0].Data)
	}
	if string(events[1].Data) != "[DONE]" {
		t.Fatalf("unexpected done: %q", events[1].Data)
	}
}

func TestParseCRLFAndComments(t *testing.T) {
	body := ": keepalive\r\n\r\nevent: delta\r\ndata: line1\r\ndata: line2\r\n\r\n"
	events, err := ParseAll(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	if events[0].Name != "delta" {
		t.Fatalf("want name delta, got %q", events[0].Name)
	}
	if string(events[0].Data) != "line1\nline2" {
		t.Fatalf("want multi-line data, got %q", events[0].Data)
	}
}

func TestParseEventTooLarge(t *testing.T) {
	big := strings.Repeat("x", 4096)
	p := NewParser(strings.NewReader("data: " + big + "\n\n")).SetMaxEventBytes(1024)
	if _, err := p.Next(); err != ErrEventTooLarge {
		t.Fatalf("want ErrEventTooLarge, got %v", err)
	}
}

func TestParseStreamingChunks(t *testing.T) {
	// 模拟跨包拼接：一次只喂一个字节。
	src := "data: abc\n\ndata: [DONE]\n\n"
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < len(src); i++ {
			pw.Write([]byte{src[i]})
		}
		pw.Close()
	}()
	events, err := ParseAll(pr)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("want 2 events, got %d: %+v", len(events), events)
	}
	if string(events[0].Data) != "abc" {
		t.Fatalf("got %q", events[0].Data)
	}
}

func TestWriteEvent(t *testing.T) {
	var sb strings.Builder
	if err := WriteEvent(&sb, Event{Name: "delta", Data: []byte("a\nb")}); err != nil {
		t.Fatal(err)
	}
	want := "event: delta\ndata: a\ndata: b\n\n"
	if sb.String() != want {
		t.Fatalf("want %q got %q", want, sb.String())
	}
}
