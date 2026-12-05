package api

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// sseWriter 负责把结构化数据写成 OpenAI 风格的 SSE 事件流。
// 心跳协程与业务协程会并发写入，因此所有写出都加锁。
type sseWriter struct {
	w    http.ResponseWriter
	f    http.Flusher
	once sync.Once
	mu   sync.Mutex
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	s := &sseWriter{w: w}
	if f, ok := w.(http.Flusher); ok {
		s.f = f
	}
	return s
}

func (s *sseWriter) start() {
	s.once.Do(func() {
		h := s.w.Header()
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-cache, no-transform")
		h.Set("Connection", "keep-alive")
		// 关闭 Nginx 等反向代理的缓冲，保证流式内容即时可见。
		h.Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(http.StatusOK)
		s.flush()
	})
}

// sseLinePool 复用 SSE 事件行缓冲，降低高并发流式下的 GC 压力。
// 存 *[]byte 以便 append 增长后的底层数组也能被复用。
var sseLinePool = sync.Pool{New: func() any { b := make([]byte, 0, 256); return &b }}

func (s *sseWriter) send(v any) error {
	return s.sendEvent("", v)
}

// sendEvent 与 send 相同，但支持 SSE 的 event 字段。
// Anthropic Messages 的流式协议要求每个事件都带 event: 名称，OpenAI/Gemini 则只用 data:。
func (s *sseWriter) sendEvent(event string, v any) error {
	buf, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	// 把 "event: xxx\ndata: " + json + "\n\n" 拼成一条连续字节一次写出，
	// 避免每 chunk 多两次 bufio 拷贝（高吞吐流式下累积可观）。
	linep := sseLinePool.Get().(*[]byte)
	line := (*linep)[:0]
	if event != "" {
		line = append(line, "event: "...)
		line = append(line, event...)
		line = append(line, '\n')
	}
	line = append(line, "data: "...)
	line = append(line, buf...)
	line = append(line, '\n', '\n')
	_, werr := s.w.Write(line)
	*linep = line
	sseLinePool.Put(linep)
	if werr != nil {
		return werr
	}
	s.flush()
	return nil
}

func (s *sseWriter) done() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	_, _ = s.w.Write([]byte("data: [DONE]\n\n"))
	s.flush()
}

// ping 发送一条 SSE 注释行，用于在长时间无输出时保持连接。
func (s *sseWriter) ping() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	_, _ = s.w.Write([]byte(": keep-alive\n\n"))
	s.flush()
}

// startSSEHeartbeat 启动后台心跳，返回幂等的停止函数（可多次调用）。
//
// 为什么需要：Agent 一轮工具调用最长 90s，期间没有任何 SSE 事件写出，
// 中间段反向代理与浏览器会按空闲超时主动断开，用户看到的是「转圈后突然空白」。
// 心跳写的是注释行（`: keep-alive`），按规范客户端必须忽略，不影响协议语义。
func startSSEHeartbeat(s *sseWriter, every time.Duration) func() {
	if s == nil || every <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.ping()
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// pad 补写约 kb 千字节的 SSE 注释行，0 或负值直接返回。
//
// 为什么需要它：某些内网穿透服务（节点小宝的边缘）对源站响应开着 proxy_buffering，
// 而且**不理会上游声明的 X-Accel-Buffering: no**。缓冲区不填满就不往客户端刷，
// 于是 start() 写的响应头、抢发的 role 帧、15s 一条的心跳全被囤在缓冲区里，
// 客户端看到的就是「请求挂起」——直到上游真正吐出内容把缓冲区撑满才放行，
// 或者等到边缘自己的超时（实测 300s）一刀 504，客户端连一个字节都没收到。
//
// 注释行按 SSE 规范必须被客户端忽略，所以补多少都不改变协议语义，
// 纯粹是用体积换「让反代赶紧把已经收到的东西刷出去」。
// 代价是每次抢发多走 kb KB 流量，穿透服务按流量计费时要注意。
func (s *sseWriter) pad(kb int) {
	if kb <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.start()
	// 每行 480 字节左右：行数不至于太多，也远低于常见代理的行长上限。
	const lineLen = 480
	line := make([]byte, lineLen+1)
	line[0] = ':'
	for i := 1; i < lineLen; i++ {
		line[i] = 'x'
	}
	line[lineLen] = '\n'
	for written := 0; written < kb*1024; written += len(line) {
		if _, err := s.w.Write(line); err != nil {
			return
		}
	}
	s.flush()
}

func (s *sseWriter) flush() {
	if s.f != nil {
		s.f.Flush()
	}
}

func randRead(b []byte) (int, error) { return rand.Read(b) }
