// Package resume 模拟批量任务的断点续跑，用实验验证两条引理：
//
//  1. 进度只留在内存里，重启即丢失，续跑等价于从头再跑；
//     只有落地标记（持久化 checkpoint）才能让续跑起点晚于 0。
//  2. 标记粒度 g 决定重复上界：崩溃在第 k 行时，
//     重复处理条数 D = k mod g ∈ [0, g-1]。
//
// 模拟器负责生成任务日志，Verify 逐条扫描日志独立数出重复行，
// 两边数字必须一致，才算核对通过。
package resume

import (
	"bufio"
	"fmt"
	"io"
)

// Params 描述一次批量任务的模拟参数。
type Params struct {
	Rate        int   // 处理速率，行/秒
	DurationSec int   // 任务总时长，秒
	Granularity int64 // 落地标记粒度（行），0 表示不落地（进度只在内存）
	CrashLine   int64 // 崩溃时已处理的行数 k
}

// Total 任务总行数 N。
func (p Params) Total() int64 { return int64(p.Rate) * int64(p.DurationSec) }

// Stats 是一次模拟的统计结果。
type Stats struct {
	Total            int64 // 任务总行数 N
	CrashLine        int64 // 崩溃点 k
	ResumeFrom       int64 // 续跑起点 m（最后一个落地标记）
	Duplicates       int64 // 重复处理行数 D = k - m
	CheckpointWrites int64 // 落地标记写次数 W
	WrittenLines     int64 // 实际写入日志的行数（含重复）
}

// Simulate 跑一遍任务：run=1 处理到 CrashLine 模拟崩溃，
// 再从最后一个落地标记处以 run=2 续跑到结束，每处理一行写一条日志。
// 落地标记本身只计数（CheckpointWrites），其持久化成本在建模时按每次
// 一次 fsync 折算，不在模拟里真实刷盘。
func Simulate(w io.Writer, p Params) Stats {
	bw := bufio.NewWriter(w)
	s := Stats{Total: p.Total(), CrashLine: p.CrashLine}
	var seq int64
	write := func(run, line int64) {
		seq++
		fmt.Fprintf(bw, "run=%d seq=%08d line=L%08d\n", run, seq, line)
	}
	// run 1：处理到崩溃点，期间每 g 行落一次标记。
	for i := int64(1); i <= p.CrashLine; i++ {
		write(1, i)
		if p.Granularity > 0 && i%p.Granularity == 0 {
			s.CheckpointWrites++
			s.ResumeFrom = i // 崩溃后唯一幸存的进度
		}
	}
	// run 2：从最后一个落地标记续跑；无标记（g=0）则从头再来。
	for i := s.ResumeFrom + 1; i <= s.Total; i++ {
		write(2, i)
		if p.Granularity > 0 && i%p.Granularity == 0 {
			s.CheckpointWrites++
		}
	}
	bw.Flush()
	s.Duplicates = s.CrashLine - s.ResumeFrom
	s.WrittenLines = seq
	return s
}

// VerifyStats 是逐条核对日志得到的独立统计。
type VerifyStats struct {
	Lines      int64  // 日志总行数
	Run1       int64  // 崩溃前处理的行数
	Run2       int64  // 续跑处理的行数
	Duplicates int64  // 重复出现的 line id 数
	FirstDup   string // 第一个重复的 line id（无则空）
}

// Verify 逐行扫描任务日志，独立数出重复处理的行。
func Verify(r io.Reader) (VerifyStats, error) {
	var v VerifyStats
	seen := make(map[string]struct{})
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var run, seq int64
		var id string
		if _, err := fmt.Sscanf(sc.Text(), "run=%d seq=%d line=%s", &run, &seq, &id); err != nil {
			return v, fmt.Errorf("bad log line %q: %w", sc.Text(), err)
		}
		v.Lines++
		switch run {
		case 1:
			v.Run1++
		case 2:
			v.Run2++
		}
		if _, dup := seen[id]; dup {
			v.Duplicates++
			if v.FirstDup == "" {
				v.FirstDup = id
			}
		} else {
			seen[id] = struct{}{}
		}
	}
	return v, sc.Err()
}
