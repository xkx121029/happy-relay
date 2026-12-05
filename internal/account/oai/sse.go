package oai

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

func nowUnix() int64 { return time.Now().Unix() }

// Chunk 是 OpenAI chat.completion.chunk 的骨架。
type Chunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []ChunkChoice `json:"choices"`
	Usage   *Usage        `json:"usage,omitempty"`
}

// ChunkChoice 是流式选择项。
type ChunkChoice struct {
	Index        int            `json:"index"`
	Delta        map[string]any `json:"delta"`
	FinishReason any            `json:"finish_reason"`
}

// Emit 向 w 写一条 SSE data 行并 flush。
func Emit(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
		return err
	}
	if f, ok := w.(interface{ Flush() }); ok {
		f.Flush()
	}
	return nil
}

// EmitRaw 原样写一条 data 行（用于透传上游已符合 OpenAI 格式的分片）。
func EmitRaw(w io.Writer, data []byte) error {
	if _, err := fmt.Fprintf(w, "data: %s\n\n", strings.TrimSpace(string(data))); err != nil {
		return err
	}
	if f, ok := w.(interface{ Flush() }); ok {
		f.Flush()
	}
	return nil
}

// EmitDelta 输出一条增量分片。finish 传 nil 表示未结束。
func EmitDelta(w io.Writer, id, model string, delta map[string]any, finish any) error {
	return Emit(w, Chunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: nowUnix(),
		Model:   model,
		Choices: []ChunkChoice{{Index: 0, Delta: delta, FinishReason: finish}},
	})
}

// EmitUsage 输出一条只有 usage 的分片（OpenAI 的 include_usage 行为）。
func EmitUsage(w io.Writer, id, model string, u Usage) error {
	return Emit(w, Chunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: nowUnix(),
		Model:   model,
		Choices: []ChunkChoice{},
		Usage:   &u,
	})
}

// EmitDone 输出结束标记。
func EmitDone(w io.Writer) error {
	return EmitRaw(w, []byte("[DONE]"))
}

// SSEEvent 是解析出的一条 SSE 事件。
type SSEEvent struct {
	Event string
	Data  string
}

// ScanSSE 逐条解析 SSE（兼容 \n\n 与 \r\n\r\n 分隔）。
func ScanSSE(r io.Reader, fn func(SSEEvent) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var event, data string
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			if data != "" || event != "" {
				if err := fn(SSEEvent{Event: event, Data: data}); err != nil {
					return err
				}
			}
			event, data = "", ""
			continue
		}
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			d := strings.TrimPrefix(line, "data:")
			d = strings.TrimPrefix(d, " ")
			if data == "" {
				data = d
			} else {
				data += "\n" + d
			}
		}
	}
	if data != "" || event != "" {
		return fn(SSEEvent{Event: event, Data: data})
	}
	return sc.Err()
}
