package api

import (
	"testing"

	"happy-relay/internal/relay"
)

// 模拟一个典型上游 chunk（约 30 字），用来衡量每次 emit 的开销。
const benchChunk = "这是一段模拟流式输出分片的文本内容，用来衡量每次 emit 的额外开销。"

func benchDeltas(n int) []relay.StreamDelta {
	ds := make([]relay.StreamDelta, 0, n)
	for i := 0; i < n; i++ {
		ds = append(ds, relay.StreamDelta{Content: benchChunk})
	}
	return ds
}

// BenchmarkSmoothEmitTransparent 量化「上游速率在设定速率内、不触发节流」时
// smoothEmit 令牌桶包装的每 chunk 开销。用极高速率让令牌桶永不触发节流，
// 对照 Off 即可看出包装本身近乎零开销（正常流式应与裸接上游一致）。
func BenchmarkSmoothEmitTransparent(b *testing.B) {
	s := &Server{}
	s.opts.Store(&Options{StreamSmooth: true, StreamRate: 1 << 30})
	ds := benchDeltas(400)
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		emit := s.smoothEmit(func(d relay.StreamDelta) error { return nil })
		for _, d := range ds {
			if err := emit(d); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkSmoothEmitOff 对照：关闭平滑时 smoothEmit 应直接透传，零额外节流逻辑。
func BenchmarkSmoothEmitOff(b *testing.B) {
	s := &Server{}
	s.opts.Store(&Options{StreamSmooth: false})
	ds := benchDeltas(400)
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		emit := s.smoothEmit(func(d relay.StreamDelta) error { return nil })
		for _, d := range ds {
			if err := emit(d); err != nil {
				b.Fatal(err)
			}
		}
	}
}
