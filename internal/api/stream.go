package api

import (
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"happy-relay/internal/relay"
)

const (
	// smoothChunkRunes 是平滑输出时每段的字符数，越小越细腻。
	smoothChunkRunes = 4
	// maxSmoothLag 是单次增量允许的最大积压时长。超过则本次直接尽快下发，
	// 不再把一大块内容拖成数秒的匀速慢放（这是「比裸接上游慢」的主因）。
	maxSmoothLag = 600 * time.Millisecond
)

// smoothEmit 把上游一次吐出的长文本按目标速率均匀下发，让客户端流式观感更顺。
// 设计目标：只在「上游突然灌一大块」时做平滑，绝不把整体输出速率压到比上游实际更慢。
//
// 用令牌桶实现：令牌按 StreamRate 持续累积，桶容量 = maxSmoothLag 内可发的字符数，
// 因此短暂的突发可以瞬时放行；只有持续超出设定速率的部分才会被节流，且单次增量最多只
// 延后 maxSmoothLag，不会被拖成匀速慢放。这样正常流式（每段都远小于桶容量）与裸接上游
// 几乎无差异，只有厂商一次性回吐超大块时才会被摊平到 600ms 内下发。
func (s *Server) smoothEmit(emit relay.StreamFunc) relay.StreamFunc {
	opts := s.options()
	if emit == nil || !opts.StreamSmooth || opts.StreamRate <= 0 {
		return emit
	}
	rate := float64(opts.StreamRate)
	capacity := rate * maxSmoothLag.Seconds() // 桶容量（字符）：突发可瞬间放行的上限
	tokens := capacity                        // 起始满桶，首段突发直接透传
	last := time.Now()
	return func(d relay.StreamDelta) error {
		// 空正文的增量（结束标记、用量、纯工具调用）直接透传。
		if d.Content == "" {
			return emit(d)
		}
		// 用 RuneCount 计数字数（不分配），避免透明路径每 chunk 都建 []rune 切片。
		n := utf8.RuneCountInString(d.Content)
		now := time.Now()
		// 按真实流逝时间补充令牌。
		tokens += rate * now.Sub(last).Seconds()
		if tokens > capacity {
			tokens = capacity
		}
		last = now
		// 计算需要节流的量：超出桶容量的那部分必须按速率慢慢还。
		deficit := float64(n) - tokens
		if deficit < 0 {
			deficit = 0
		}
		tokens -= float64(n)
		if tokens < 0 {
			tokens = 0
		}
		// 无需节流（突发在桶容量内）：整段直接下发，不做 4 字碎片拆分。
		// 碎片拆分会无谓放大 SSE 事件数与 flush 次数（每片都走一次 json 序列化 + 系统调用），
		// 反而拖慢流式；此分支让正常流式与裸接上游的 chunk 粒度完全一致。
		if deficit <= 0 {
			return emit(d)
		}
		// 需要节流：把 n 个字符摊在 paceDur 内下发；摊分时长封顶 maxSmoothLag，
		// 这样即便上游远快于设定速率，单段最多也只晚 maxSmoothLag，不会匀速慢放。
		// 到这里才需要按 rune 切片做细粒度摊分，透明路径不会进入、零额外分配。
		runes := []rune(d.Content)
		paceDur := time.Duration(deficit / rate * float64(time.Second))
		if paceDur > maxSmoothLag {
			paceDur = maxSmoothLag
		}
		numChunks := (n + smoothChunkRunes - 1) / smoothChunkRunes
		for i := 0; i < n; i += smoothChunkRunes {
			end := i + smoothChunkRunes
			if end > n {
				end = n
			}
			if paceDur > 0 {
				target := now.Add(time.Duration(float64(i/smoothChunkRunes) / float64(numChunks) * float64(paceDur)))
				if wait := target.Sub(time.Now()); wait > 0 {
					time.Sleep(wait)
				}
			}
			part := relay.StreamDelta{Content: string(runes[i:end])}
			if i == 0 {
				part.Role = d.Role
				part.Reasoning = d.Reasoning
			}
			if end >= n {
				part.ToolCalls = d.ToolCalls
				part.FinishReason = d.FinishReason
				part.Usage = d.Usage
			}
			if err := emit(part); err != nil {
				return err
			}
		}
		return nil
	}
}

// startHeartbeat 周期发送 SSE 注释行，防止中间代理因长时间空闲而断开连接。
// 返回的停止函数会等待心跳协程退出，确保之后不再有并发写入。
func (s *Server) startHeartbeat(sse *sseWriter) func() {
	interval := s.options().HeartbeatSec
	if interval <= 0 {
		return func() {}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Duration(interval) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				sse.ping()
			}
		}
	}()
	return func() {
		close(stop)
		wg.Wait()
	}
}

// streamPreludeDelay 是上游迟迟不吐字时抢发首个数据帧的等待时间。
// 取 1.2s：绝大多数上游错误（鉴权、参数、限流）在远短于它的时间内就返回了，
// 不会被抢发污染；而真正慢的上游（排队、长时间思考）在这个点之后才让客户端干等。
const streamPreludeDelay = 1200 * time.Millisecond

// streamPadInterval 是静默期补写填充的最小间隔。
// 取 100s：实测边缘超时是 300s，100s 的间隔能留出两次余量；同时不至于把流量烧得太快。
const streamPadInterval = 100 * time.Second

// startQuietPad 在上游长时间不出字时周期性补写 SSE 填充，返回的停止函数会等协程退出。
//
// 为什么需要二次补写：首次填充把边缘缓冲区撑满、逼它刷了一次，但缓冲区随之清空。
// 若上游又一次长时间沉默（思考 → 沉默 → 再思考），心跳每条约 14 字节，永远攒不够
// 那个约 12.3 KB 的阈值，客户端会重新回到「一个字节都收不到」的状态；要是边缘的超时
// 按「距上次写给客户端」计算，连接照样会断。
//
// 只在真的静默时才补：上游正常出字时，内容本身就会把缓冲区填满，不需要额外流量。
// lastContent 记录上游最后一次吐出内容的时刻（UnixNano），0 表示还没出过字。
// interval 由调用方传入，便于测试用小值。
func (s *Server) startQuietPad(sse *sseWriter, kb int, interval time.Duration, lastContent *atomic.Int64) func() {
	if kb <= 0 || interval <= 0 {
		return func() {}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if t := lastContent.Load(); t != 0 && time.Since(time.Unix(0, t)) < interval {
					continue // 上游还在出字，内容自己会填满缓冲区
				}
				sse.pad(kb)
			}
		}
	}()
	return func() {
		close(stop)
		wg.Wait()
	}
}

// streamPrelude 保证流式的「首发 role 帧」只会发一次。
//
// 为什么需要抢发：上游思考/排队时可以几十秒不吐一个字。这段时间里若只靠
// startHeartbeat 的 ": keep-alive" 注释行续命，中间代理确实不会断
// （proxy_read_timeout 是按「两次读取之间」计算的，注释行会重置它），
// 但注释行对绝大多数客户端库是不可见的——它们只在 data: 行上累计内容，
// 于是表现为「请求挂起」，客户端自身的超时（常见 55~60s）一到就断开，
// 服务端只能记下一句 context canceled，用户看到的就是网关超时。
//
// 抢发的内容刻意只选 role 帧：它是 OpenAI 流式的第一帧，所有客户端都认识，
// 不带任何正文，不会和上游增量混淆；真正的错误仍然走原有的 HTTP / 流内错误语义。
type streamPrelude struct {
	mu   sync.Mutex
	sent bool
	send func()
}

// fire 发首发帧；已发过则什么都不做。定时器协程与上游增量协程会竞争调用它。
func (p *streamPrelude) fire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sent {
		return
	}
	p.sent = true
	p.send()
}

// arm 注册延迟抢发，返回的停止函数用于「上游已经出字」时取消还没触发的定时器。
func (p *streamPrelude) arm(delay time.Duration) func() {
	t := time.AfterFunc(delay, p.fire)
	return func() { t.Stop() }
}
