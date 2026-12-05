package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 首发 role 帧的抢发与增量路径会竞争，必须保证全局只发一次：
// 客户端按「同名 string 字段直接拼接」的规则合并 delta，重发 role 会变成 assistantassistant。

func TestStreamPreludeFiresOnce(t *testing.T) {
	var mu sync.Mutex
	n := 0
	p := &streamPrelude{send: func() {
		mu.Lock()
		n++
		mu.Unlock()
	}}
	stop := p.arm(5 * time.Millisecond)
	defer stop()

	time.Sleep(40 * time.Millisecond) // 等定时器抢发
	p.fire()                          // 定时器已发过：手动再触发必须空转
	p.fire()

	mu.Lock()
	defer mu.Unlock()
	if n != 1 {
		t.Fatalf("首发帧只能发一次，实际发了 %d 次", n)
	}
}

func TestStreamPreludeStoppedBeforeFire(t *testing.T) {
	n := 0
	p := &streamPrelude{send: func() { n++ }}
	stop := p.arm(10 * time.Millisecond)
	stop() // 上游已经出字：取消还没触发的抢发
	time.Sleep(40 * time.Millisecond)
	if n != 0 {
		t.Fatalf("取消后不应再抢发，实际 %d 次", n)
	}
	p.fire() // 之后由上游增量路径负责发首发帧
	if n != 1 {
		t.Fatalf("增量路径应能发首发帧，实际 %d 次", n)
	}
}

// 抢发与首个增量同时到达时只能有一个赢家：并发打 50 枪，总数必须是 1。
func TestStreamPreludeConcurrentSingleFire(t *testing.T) {
	var mu sync.Mutex
	n := 0
	p := &streamPrelude{send: func() {
		mu.Lock()
		n++
		mu.Unlock()
		time.Sleep(time.Millisecond) // 放大竞争窗口
	}}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.fire()
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if n != 1 {
		t.Fatalf("并发下首发帧仍须只发一次，实际 %d 次", n)
	}
}

// TestStreamPreludeBeatsSilentUpstream 回归「大 max_tokens + 长输出挂起」。
//
// 线上实测：nim-agent + reasoning_effort=high 时上游要 212 秒才吐第一个字。
// 那段时间里 relay 只发不可见的 ": keep-alive" 注释行，绝大多数客户端库
// 只认 data: 行，于是判定请求挂起，自身超时（常见 55~60s）一到就断开——
// 服务端只能记下一句 context canceled，用户看到的就是「网关超时」。
//
// 本测试用「先沉默 3 秒」的假上游复现该场景，断言客户端远早于上游沉默结束
// 就收到首发数据帧。
func TestStreamPreludeBeatsSilentUpstream(t *testing.T) {
	const silence = 3 * time.Second
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(silence) // 上游排队 / 深度思考：长时间一个字节都不给
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		_, _ = w.Write([]byte(`data: {"id":"u1","choices":[{"index":0,"delta":{"content":"迟到的内容"},"finish_reason":null}]}` + "\n\n"))
		f.Flush()
		_, _ = w.Write([]byte(`data: {"id":"u1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"))
		f.Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		f.Flush()
	}))
	defer up.Close()

	s := finishReasonServer(t)
	key := setupWBRoute(t, s, up.URL)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	req, err := http.NewRequest("POST", srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"test-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("构造请求失败：%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")

	t0 := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}

	var firstAt time.Duration
	var roles, contents []string
	var finish string
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue // 心跳注释行走这里
		}
		data := strings.TrimPrefix(line, "data: ")
		if firstAt == 0 {
			firstAt = time.Since(t0)
		}
		if data == "[DONE]" {
			break
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			continue
		}
		choices, _ := m["choices"].([]any)
		for _, cv := range choices {
			ch, _ := cv.(map[string]any)
			if ch == nil {
				continue
			}
			d, _ := ch["delta"].(map[string]any)
			if d != nil {
				if r, _ := d["role"].(string); r != "" {
					roles = append(roles, r)
				}
				if c, _ := d["content"].(string); c != "" {
					contents = append(contents, c)
				}
			}
			if fr, _ := ch["finish_reason"].(string); fr != "" {
				finish = fr
			}
		}
	}

	if firstAt <= 0 {
		t.Fatalf("一个数据帧都没收到")
	}
	// 关键断言：首发帧必须远早于上游沉默结束，否则客户端会在沉默中超时。
	if firstAt > silence/2 {
		t.Fatalf("首发数据帧等了 %v（上游沉默 %v），客户端仍会被判定挂起", firstAt, silence)
	}
	if len(roles) != 1 || roles[0] != "assistant" {
		t.Fatalf("首发帧应且只应带一次 role=assistant，实际 %v", roles)
	}
	if strings.Join(contents, "") != "迟到的内容" {
		t.Fatalf("上游迟到内容必须照常送达，实际 %q", strings.Join(contents, ""))
	}
	if finish != "stop" {
		t.Fatalf("应收到尾 finish_reason=stop，实际 %q", finish)
	}
	t.Logf("首发帧 %v（上游沉默 %v），role 帧 1 次，正文 %q，finish=%s", firstAt, silence, strings.Join(contents, ""), finish)
}

// TestStreamHeadersSentBeforeUpstreamResponds 回归「第三方要等整段生成完才拿到响应头」。
// 上游连响应头都不发时，relay 仍应立刻给客户端 200 + SSE 头；后续上游错误走流内事件。
// 旧实现把 WriteHeader+Flush 挂在首次输出，响应头要等首个增量、心跳或 1.2s 抢发。
func TestStreamHeadersSentBeforeUpstreamResponds(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // 模拟上游排队/深度思考：迟迟连响应头都不发
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		_, _ = w.Write([]byte(`data: {"id":"u1","choices":[{"index":0,"delta":{"content":"迟到的内容"},"finish_reason":"stop"}]}` + "\n\n"))
		f.Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		f.Flush()
	}))
	t.Cleanup(up.Close)

	s := finishReasonServer(t)
	key := setupWBRoute(t, s, up.URL)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	req, err := http.NewRequest("POST", srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"test-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("构造请求失败：%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")

	t0 := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	headerAt := time.Since(t0)
	t.Cleanup(func() { _ = resp.Body.Close() })
	// 最后注册的 cleanup 最先执行：先放上游，再关响应、关测试服务器，避免 Close 卡住。
	t.Cleanup(func() { close(release) })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("期望 SSE Content-Type，实际 %q", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("期望关闭反代缓冲，实际 X-Accel-Buffering=%q", got)
	}
	// 1.2s 抢发前的响应头才算「与上游解耦」；留 800ms 容纳本机调度抖动。
	if headerAt > 800*time.Millisecond {
		t.Fatalf("响应头等了 %v，仍在等上游或首次输出", headerAt)
	}
	t.Logf("上游尚未返回时，客户端在 %v 收到 200 + SSE 响应头", headerAt)
}

func TestSSEPadFillsBufferAndStaysProtocolSafe(t *testing.T) {
	rec := httptest.NewRecorder()
	w := newSSEWriter(rec)

	w.pad(0)
	if rec.Body.Len() != 0 {
		t.Fatalf("pad(0) 不该写任何东西，实际 %d 字节", rec.Body.Len())
	}

	const kb = 8
	w.pad(kb)
	body := rec.Body.String()
	// pad 的语义是「至少 kb KB」：每行 480 字节，最后一行会超出一点，
	// 所以只断言下限和上限（不超过 kb+1 KB），不要求精确相等。
	if got := len(body); got < kb*1024 || got >= (kb+1)*1024 {
		t.Fatalf("pad(%d) 应写 %d~%d 字节，实际 %d", kb, kb*1024, (kb+1)*1024-1, got)
	}

	// 每一行都必须是 SSE 注释行（以 ':' 开头），否则客户端可能把它当字段解析。
	for i, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if !strings.HasPrefix(line, ":") {
			t.Fatalf("第 %d 行不是注释行：%q", i, line)
		}
	}
	// 补写必须把响应头一并刷出去，否则反代照样看不到东西。
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("pad 之后 Content-Type 仍是 %q，响应头没发出去", ct)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("pad 之后状态码 = %d，应为 200", rec.Code)
	}
}

func TestSSEPadAfterSendKeepsDataFramesIntact(t *testing.T) {
	rec := httptest.NewRecorder()
	w := newSSEWriter(rec)

	if err := w.send(map[string]any{"hello": "world"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	w.pad(4)

	body := rec.Body.String()
	// data 帧必须完整保留在开头，且只出现一次。
	if !strings.HasPrefix(body, "data: ") {
		t.Fatalf("send 的内容不在开头：%q", body[:min(40, len(body))])
	}
	if n := strings.Count(body, "data: "); n != 1 {
		t.Fatalf("data: 出现了 %d 次，应为 1（pad 只写注释行）", n)
	}
	if !strings.Contains(body, `"hello":"world"`) {
		t.Fatalf("send 的内容被 pad 污染了：%q", body[:min(80, len(body))])
	}
}

// TestStreamPadReachesClientBeforeUpstreamSpeaks 锁住填充的核心价值：
// 上游长时间沉默时，客户端必须在沉默结束前就收到字节。
//
// 这正是在「不理会 X-Accel-Buffering 的缓冲型反代」后面唯一还能起作用的招——
// 角色帧和心跳都太小，填不满反代缓冲区，会被一起囤住；补写注释把体积撑上去，
// 反代才会把已经收到的东西刷给客户端。详见 sseWriter.pad 的注释。
func TestStreamPadReachesClientBeforeUpstreamSpeaks(t *testing.T) {
	const silence = 3 * time.Second
	const padKB = 8

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(silence)
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		_, _ = w.Write([]byte(`data: {"id":"u1","choices":[{"index":0,"delta":{"content":"迟到的内容"},"finish_reason":null}]}` + "\n\n"))
		f.Flush()
		_, _ = w.Write([]byte(`data: {"id":"u1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"))
		f.Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		f.Flush()
	}))
	defer up.Close()

	s := finishReasonServer(t)
	key := setupWBRoute(t, s, up.URL)
	s.opts.Store(&Options{StreamPadKB: padKB, HeartbeatSec: 15})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	req, err := http.NewRequest("POST", srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"test-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("构造请求失败：%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")

	t0 := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("期望 200，实际 %d", resp.StatusCode)
	}

	// 逐段读原始字节：量「首个字节到达时间」和「累计收到多少字节」。
	var firstByteAt time.Duration
	received := 0
	buf := make([]byte, 4096)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if firstByteAt == 0 {
				firstByteAt = time.Since(t0)
			}
			received += n
		}
		if rerr != nil {
			break
		}
	}

	if firstByteAt <= 0 {
		t.Fatalf("一个字节都没收到")
	}
	// 关键断言：字节必须在沉默结束前到达，否则填充毫无意义。
	if firstByteAt > silence/2 {
		t.Fatalf("首个字节等了 %v（上游沉默 %v），填充没能让客户端提前拿到数据", firstByteAt, silence)
	}
	// 填充量必须真的送到客户端，否则只是本地写入了。
	if received < padKB*1024 {
		t.Fatalf("客户端只收到 %d 字节，填充的 %d KB 没送出去", received, padKB*1024)
	}
	t.Logf("首个字节 %v（上游沉默 %v），累计收到 %d 字节", firstByteAt, silence, received)
}

func TestStartQuietPad(t *testing.T) {
	s := &Server{}

	t.Run("关闭时完全不写", func(t *testing.T) {
		rec := httptest.NewRecorder()
		stop := s.startQuietPad(newSSEWriter(rec), 0, 10*time.Millisecond, &atomic.Int64{})
		time.Sleep(60 * time.Millisecond)
		stop()
		if rec.Body.Len() != 0 {
			t.Fatalf("kb=0 时不该写任何东西，实际 %d 字节", rec.Body.Len())
		}
	})

	t.Run("上游沉默时按间隔补写", func(t *testing.T) {
		rec := httptest.NewRecorder()
		var lastContent atomic.Int64 // 0 = 从没出过字
		stop := s.startQuietPad(newSSEWriter(rec), 8, 25*time.Millisecond, &lastContent)
		time.Sleep(120 * time.Millisecond)
		stop()
		// 120ms / 25ms ≈ 4 次，每次 8KB；只断言「补过了」和「量级对」。
		if n := rec.Body.Len(); n < 8*1024 || n > 8*1024*8 {
			t.Fatalf("沉默期应补写若干份 8KB，实际 %d 字节", n)
		}
	})

	// 抑制窗口是「内容年龄 < interval」。要观察到一次被抑制的 tick，
	// 必须让 tick 落在内容刷新之后的 interval 之内，所以先等一轮补写、
	// 再刷新内容，看下一个 tick 是否被跳过。
	t.Run("内容还新鲜时抑制补写", func(t *testing.T) {
		rec := httptest.NewRecorder()
		var lastContent atomic.Int64
		// 间隔取 100ms 而非 40ms：原值下「等 50ms 确认第一轮补过」只留 10ms 余量，
		// 机器一忙 tick 还没来得及跑断言就先执行了，测试会随机红。
		// 拉长到 2.5 倍间隔后各阶段余量都在 40ms 以上，仍能真实覆盖「新鲜内容抑制补写」。
		const interval = 100 * time.Millisecond
		stop := s.startQuietPad(newSSEWriter(rec), 8, interval, &lastContent)
		time.Sleep(250 * time.Millisecond) // tick@100/200ms：从没出过字 → 补过至少一次
		if rec.Body.Len() == 0 {
			t.Fatal("第一轮没补写，测试场景不成立")
		}
		lastContent.Store(time.Now().UnixNano())
		settled := rec.Body.Len()
		time.Sleep(60 * time.Millisecond) // tick@300ms：内容年龄 50ms < 100ms → 应被跳过
		stop()
		if rec.Body.Len() != settled {
			t.Fatalf("内容还新鲜就又补了 %d 字节", rec.Body.Len()-settled)
		}
	})

	t.Run("停止后不再补写", func(t *testing.T) {
		rec := httptest.NewRecorder()
		stop := s.startQuietPad(newSSEWriter(rec), 8, 20*time.Millisecond, &atomic.Int64{})
		time.Sleep(50 * time.Millisecond)
		stop()
		before := rec.Body.Len()
		if before == 0 {
			t.Fatal("停止前一次都没补写过，测试场景不成立")
		}
		time.Sleep(80 * time.Millisecond)
		if rec.Body.Len() != before {
			t.Fatalf("停止后又写了 %d 字节", rec.Body.Len()-before)
		}
	})

	t.Run("内容再次静默后恢复补写", func(t *testing.T) {
		rec := httptest.NewRecorder()
		var lastContent atomic.Int64
		const interval = 25 * time.Millisecond
		stop := s.startQuietPad(newSSEWriter(rec), 8, interval, &lastContent)
		time.Sleep(60 * time.Millisecond) // 沉默两轮，先补几次
		if rec.Body.Len() == 0 {
			t.Fatal("沉默期没补写，测试场景不成立")
		}
		lastContent.Store(time.Now().UnixNano()) // 上游恢复出字
		time.Sleep(interval + 15*time.Millisecond)
		duringQuietSuppression := rec.Body.Len()
		// 内容停在 60ms 那一刻，之后不再刷新；再等两轮，年龄早已超过 interval，应恢复补写。
		time.Sleep(2*interval + 20*time.Millisecond)
		stop()
		if rec.Body.Len() <= duringQuietSuppression {
			t.Fatal("内容再次静默后没有恢复补写")
		}
	})
}
