package dedup

import "testing"

// new100MiB 构造恰好 100 MiB 的确定性缓冲：1 MiB 模式块重复 100 次。
// 内容重复不影响 SHA-256 吞吐测量（摘要仍需扫描全部字节）。
func new100MiB() []byte {
	block := make([]byte, 1<<20)
	for i := range block {
		block[i] = byte(i*7 + 3)
	}
	buf := make([]byte, 0, 100<<20)
	for i := 0; i < 100; i++ {
		buf = append(buf, block...)
	}
	return buf
}

// BenchmarkSHA256_100MiB 测量对单个 100 MiB 文件计算内容标识的耗时与吞吐。
// 用法（只跑一次迭代，避免默认 benchtime 反复哈希数 GB）：
//
//	go test ./internal/dedup/ -run='^$' -bench=BenchmarkSHA256_100MiB -benchtime=1x
func BenchmarkSHA256_100MiB(b *testing.B) {
	data := new100MiB()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ContentID(data)
	}
}
