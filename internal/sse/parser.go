// Package sse 实现 Server-Sent Events 解析：不整包缓冲、兼容 \r\n、支持 data 跨包拼接、
// 识别 [DONE]、单事件上限可配（默认 1MB，超限报错由调用方转估算）。
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// Event 一个完整 SSE 事件。
type Event struct {
	Name string
	Data []byte
}

// ErrEventTooLarge 单事件超过上限。
var ErrEventTooLarge = errors.New("sse: event exceeds max size")

// ErrLineTooLong 单行超过上限。
var ErrLineTooLong = errors.New("sse: line exceeds max size")

const (
	defaultMaxEventBytes = 1 << 20  // 1MB
	defaultBufSize       = 32 << 10 // 32KB 行缓冲
)

// Parser 流式解析器。
type Parser struct {
	r   *bufio.Reader
	max int
}

// NewParser 创建解析器。r 不会被整包读入内存。
func NewParser(r io.Reader) *Parser {
	return &Parser{r: bufio.NewReaderSize(r, defaultBufSize), max: defaultMaxEventBytes}
}

// SetMaxEventBytes 设置单事件上限。
func (p *Parser) SetMaxEventBytes(n int) *Parser {
	if n > 0 {
		p.max = n
	}
	return p
}

// Next 返回下一个事件。流结束返回 io.EOF；单事件超限返回 ErrEventTooLarge（后续内容应放弃）。
func (p *Parser) Next() (Event, error) {
	var data []byte
	var name string
	var sawField bool
	for {
		line, err := p.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if sawField && len(bytes.TrimSpace(data)) > 0 {
					return Event{Name: name, Data: data}, nil
				}
				return Event{}, io.EOF
			}
			return Event{}, err
		}
		if len(line) == 0 {
			// 空行 = 事件边界
			if !sawField {
				continue
			}
			out := Event{Name: name, Data: data}
			if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
				return out, nil
			}
			return out, nil
		}
		switch {
		case line[0] == ':':
			// 注释/心跳，忽略
		case bytes.HasPrefix(line, []byte("data:")):
			v := line[len("data:"):]
			v = bytes.TrimPrefix(v, []byte(" "))
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, v...)
			sawField = true
			if len(data) > p.max {
				return Event{}, ErrEventTooLarge
			}
		case bytes.HasPrefix(line, []byte("event:")):
			name = string(bytes.TrimSpace(line[len("event:"):]))
			sawField = true
		case bytes.HasPrefix(line, []byte("id:")), bytes.HasPrefix(line, []byte("retry:")):
			// 本网关不使用 id/retry
		default:
			// 非标准行，按注释抛弃
		}
	}
}

// readLine 读取一行（不含行尾 \r\n），超长返回 ErrLineTooLong。
func (p *Parser) readLine() ([]byte, error) {
	line, err := p.r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// 行超过 32KB：扩大缓冲继续读，上限 p.max
		buf := append([]byte(nil), line...)
		for {
			more, e := p.r.ReadSlice('\n')
			buf = append(buf, more...)
			if len(buf) > p.max {
				return nil, ErrLineTooLong
			}
			if e == nil {
				break
			}
			if errors.Is(e, bufio.ErrBufferFull) {
				continue
			}
			if errors.Is(e, io.EOF) {
				return trimEOL(buf), nil
			}
			return nil, e
		}
		return trimEOL(buf), nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	trimmed := trimEOL(line)
	if errors.Is(err, io.EOF) {
		if len(trimmed) == 0 {
			return nil, io.EOF
		}
		return trimmed, nil
	}
	return trimmed, nil
}

func trimEOL(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	b = bytes.TrimSuffix(b, []byte("\r"))
	return b
}

// ParseAll 一次性解析全部事件（测试与小响应使用）。
func ParseAll(r io.Reader) ([]Event, error) {
	p := NewParser(r)
	var out []Event
	for {
		e, err := p.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, e)
	}
}

// ErrNilWriter 写入目标为空。
var ErrNilWriter = errors.New("sse: nil writer")

// WriteEvent 写出一个 SSE 事件（用于向客户端转发/合成事件）。
func WriteEvent(w io.Writer, e Event) error {
	if w == nil {
		return ErrNilWriter
	}
	var buf bytes.Buffer
	if e.Name != "" {
		fmt.Fprintf(&buf, "event: %s\n", e.Name)
	}
	for _, line := range bytes.Split(e.Data, []byte("\n")) {
		buf.WriteString("data: ")
		buf.Write(line)
		buf.WriteByte('\n')
	}
	buf.WriteByte('\n')
	_, err := w.Write(buf.Bytes())
	return err
}
