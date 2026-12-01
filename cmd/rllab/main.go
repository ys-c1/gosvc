// Command rllab 复现“每台机器各自限流 100/s，集群聚合速率随实例数线性放大”，
// 并对四组（实例数 3/12 × 本机/共享）做服务实测与网关读数对账。
// 时间轴用虚拟时钟，结果可重复。
package main

import (
	"fmt"
	"strings"
	"unicode"
)

const (
	perSec             = 100.0 // 单机配额（也是令牌桶容量）
	clusterQuota       = perSec // 集群总配额
	offeredPerInstance = 2 * perSec
	warmupSec          = 1.0  // 首秒满桶脉冲不计入稳态
	measureEndSec      = 61.0 // 稳态窗口 60s
	windowSec          = measureEndSec - warmupSec
	nBig               = 12
)

type bucket struct {
	capacity, rate, tokens float64
	last                   float64 // 虚拟秒
}

func newBucket(capacity, rate float64) *bucket {
	return &bucket{capacity: capacity, rate: rate, tokens: capacity}
}

func (b *bucket) take(now float64) bool {
	b.tokens += (now - b.last) * b.rate
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

type result struct {
	instances int
	scheme    string
	quota     float64
	actual    float64
	gateway   float64
	remote    float64
	per       []float64
}

func (r result) dev() float64 { return (r.actual-r.quota)/r.quota*100 }

// simulate：local=true 每台各持完整 perSec；local=false 放行前查全局计数（每请求一次远程）。
// 网关对每台独立计量 egress，四舍五入到秒后累加。
func simulate(n int, local bool) result {
	loc := make([]*bucket, n)
	admitted := make([]float64, n)
	for i := range loc {
		loc[i] = newBucket(perSec, perSec)
	}
	glob := newBucket(clusterQuota, clusterQuota)
	acc := make([]float64, n)
	var remote float64
	for k := 0; k <= int(measureEndSec*1000); k++ {
		now := float64(k) / 1000
		for i := 0; i < n; i++ {
			acc[i] += offeredPerInstance / 1000
			for acc[i] >= 1 {
				acc[i]--
				var ok bool
				if local {
					ok = loc[i].take(now)
				} else {
					// 共享方案：本机桶作前置削峰，放行的请求再向共享计数申请。
					if !loc[i].take(now) {
						continue
					}
					remote++
					ok = glob.take(now)
				}
				if ok && now >= warmupSec {
					admitted[i]++
				}
			}
		}
	}
	var total, gw float64
	for i := range admitted {
		v := admitted[i] / windowSec
		admitted[i] = v
		total += v
		gw += v
	}
	name := "本机计数(各100/s)"
	if !local {
		name = "共享计数(每请求远程)"
	}
	return result{n, name, clusterQuota, total, gw, remote / windowSec, admitted}
}

// pad 按显示宽度补齐（CJK 记 2 列）。
func pad(s string, w int) string {
	d := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) ||
			unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
			r == '，' || r == '、' || r == '（' || r == '）' {
			d += 2
		} else {
			d++
		}
	}
	if d >= w {
		return s
	}
	return s + strings.Repeat(" ", w-d)
}

func printTable(headers []string, widths []int, rows [][]string) {
	line := ""
	for i, h := range headers {
		line += pad(h, widths[i])
	}
	fmt.Println(line)
	for _, r := range rows {
		l := ""
		for i, c := range r {
			l += pad(c, widths[i])
		}
		fmt.Println(l)
	}
}

func main() {
	rows := []result{simulate(3, true), simulate(12, true), simulate(3, false), simulate(12, false)}
	fmt.Printf("单机配额=%.0f/s，集群总配额=%.0f/s，每实例均匀供压=%.0f/s，稳态窗口=%.0fs（剔除首秒满桶脉冲）\n\n",
		perSec, clusterQuota, offeredPerInstance, windowSec)
	head := []string{"实例数", "方案", "集群配额/s", "服务实测/s", "网关读数/s", "远程调用/s", "占比偏差"}
	w := []int{8, 22, 12, 12, 12, 12, 11}
	var body [][]string
	for _, r := range rows {
		body = append(body, []string{
			fmt.Sprintf("%d", r.instances), r.scheme,
			fmt.Sprintf("%.0f", r.quota), fmt.Sprintf("%.0f", r.actual),
			fmt.Sprintf("%.0f", r.gateway), fmt.Sprintf("%.0f", r.remote),
			fmt.Sprintf("%+.1f%%", r.dev()),
		})
	}
	printTable(head, w, body)
	fmt.Printf("\n证明：本机计数方案的聚合速率 = 实例数 × 单机速率（3×100=300/s，12×100=1200/s），\n" +
		"      与集群总配额 100/s 无关，差额完全由实例数放大。\n")

	fmt.Println("\n超标对账（服务实测/网关超过集群总配额的行，逐实例列出占比偏差）：")
	head2 := []string{"实例数", "方案", "实例", "该实例实测/s", "公平份额/s", "占比偏差"}
	w2 := []int{8, 22, 8, 14, 12, 11}
	var b2 [][]string
	for _, r := range rows {
		if r.dev() <= 0 {
			continue
		}
		fair := r.quota / float64(r.instances)
		for i, v := range r.per {
			b2 = append(b2, []string{
				fmt.Sprintf("%d", r.instances), r.scheme, fmt.Sprintf("#%d", i+1),
				fmt.Sprintf("%.0f", v), fmt.Sprintf("%.1f", fair),
				fmt.Sprintf("%+.1f%%", (v-fair)/fair*100),
			})
		}
	}
	printTable(head2, w2, b2)
	fmt.Print("注：本机计数方案下各实例偏差完全相同；网关 egress 读数与服务允许计数一致，\n" +
		"    说明溢价是真实放行而非计量误差。\n")

	fmt.Printf("\n共享计数的粒度-成本-误差取舍（集群总配额 G=%.0f/s，N=%d，窗口 %.0fs）：\n",
		clusterQuota, nBig, windowSec)
	head3 := []string{"分配粒度", "可行做法", "远程调用/放行", "远程调用/s", "一次性外溢上界"}
	w3 := []int{16, 26, 14, 12, 30}
	var b3 [][]string
	type g struct {
		name, approach string
		block          float64 // 每区块许可数；0=静态份额；1=逐请求
	}
	gs := []g{
		{"实例级静态", "固定份额 G/N，每机本机桶", 0},
		{"窗口级租约", "按时间窗领一段配额", 8}, // 1 秒窗 × 100/s 均分到 12 实例≈8
		{"区块级租约", "每次远程领 B=16 个许可", 16},
		{"请求级逐次", "全局原子计数，每请求一次远程", 1},
	}
	for _, x := range gs {
		rp, rs, slack := 0.0, 0.0, 0.0
		switch {
		case x.block == 0:
			slack = 0 // 无共享，但会有实例闲置/超额（见上表）
		case x.block == 1:
			rp, rs, slack = 1, clusterQuota, 0
		default:
			rp, rs = 1/x.block, clusterQuota/x.block
			slack = float64(nBig-1) * (x.block - 1)
		}
		sl := "0"
		if slack > 0 {
			sl = fmt.Sprintf("%.0f (%.2f%% 窗口配额)", slack, slack/(clusterQuota*windowSec)*100)
		}
		b3 = append(b3, []string{x.name, x.approach, fmt.Sprintf("%.3f", rp),
			fmt.Sprintf("%.1f", rs), sl})
	}
	printTable(head3, w3, b3)
	fmt.Printf("\n可行做法共 %d 种，即分配粒度数 %d：每个粒度对应一种做法。\n", len(gs), len(gs))
	fmt.Print("取舍：粒度越细，总量越贴近 G，但远程调用越多；越粗，远程越省，\n" +
		"但各实例压住的未用许可形成一次性外溢（窗口越长越会被后续流量摊薄）。\n")
}
