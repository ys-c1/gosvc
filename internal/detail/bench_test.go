package detail

import (
	"encoding/json"
	"fmt"
	"testing"
)

// 防止编译器把基准结果优化掉。
var benchSink []byte

func benchmarkRender(b *testing.B, view string) {
	b.Helper()
	keys, err := SelectKeys("", view)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		body, err := Render(1, keys)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = body
	}
}

// BenchmarkRenderCore3 公共三字段端到端（构造值+投影+序列化）。
func BenchmarkRenderCore3(b *testing.B)  { benchmarkRender(b, "core") }

// BenchmarkRenderMobile12 轻量视图 12 字段。
func BenchmarkRenderMobile12(b *testing.B) { benchmarkRender(b, "mobile") }

// BenchmarkRenderPC24 宽视图 24 字段（含 items 数组）。
func BenchmarkRenderPC24(b *testing.B) { benchmarkRender(b, "pc") }

// BenchmarkRenderFull40 写死全量 40 字段（现状路径）。
func BenchmarkRenderFull40(b *testing.B) { benchmarkRender(b, "full") }

// BenchmarkMarshalOnlyN 隔离 encoding/json 序列化本身的成本：
// 预建 N 字段 map，只测 Marshal。
func BenchmarkMarshalOnly(b *testing.B) {
	keys := Cat.AllKeys()
	for _, n := range []int{3, 12, 24, 40} {
		b.Run(fmt.Sprintf("n%d", n), func(b *testing.B) {
			m := BuildSelected(1, keys[:n])
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				body, err := json.Marshal(m)
				if err != nil {
					b.Fatal(err)
				}
				benchSink = body
			}
		})
	}
}
