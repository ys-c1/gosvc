// Command fieldprobe 是字段裁剪实验的测量/流量回放探针。
//
//	go run ./cmd/fieldprobe measure [-dir artifacts]  产出 go_measure.json
//	go run ./cmd/fieldprobe replay [-dir artifacts]   产出 gateway_access.jsonl
//	go run ./cmd/fieldprobe all                       两者都跑（默认）
//
// replay 通过真实 api.App（路由 + 恢复/请求号/鉴权/限流中间件链）发请求，
// 逐条记录网关口径的响应字节数 body_bytes 与 gzip_bytes，形成可对账的访问日志。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"gosvc/api"
	"gosvc/internal/detail"
)

const itemPool = 200 // 回放/权重统计使用的订单 id 池 1..200

// ---- 测量结果结构 ----

type equalPoint struct {
	N     int `json:"n"`
	Bytes int `json:"bytes"`
}

type curvePoint struct {
	N              int   `json:"n"`
	Bytes          int   `json:"bytes"`
	GzipBytes      int   `json:"gzip_bytes"`
	RenderNSMedian int64 `json:"render_ns_median"`
	MarshalNSMedian int64 `json:"marshal_ns_median"`
}

type subsetPoint struct {
	N         int     `json:"n"`
	MeanBytes float64 `json:"mean_bytes"`
	MinBytes  int     `json:"min_bytes"`
	MaxBytes  int     `json:"max_bytes"`
}

type fieldWeight struct {
	Key            string  `json:"key"`
	MeanEntryBytes float64 `json:"mean_entry_bytes"`
	MinEntryBytes  int     `json:"min_entry_bytes"`
	MaxEntryBytes  int     `json:"max_entry_bytes"`
}

type groupMeasure struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	View             string   `json:"view"`
	FieldCount       int      `json:"field_count"`
	Fields           []string `json:"fields"`
	RefBytes         int      `json:"ref_bytes"`
	RefGzipBytes     int      `json:"ref_gzip_bytes"`
	MeanBytes        float64  `json:"mean_bytes"`
	MeanGzipBytes    float64  `json:"mean_gzip_bytes"`
	RenderNSMedian   int64    `json:"render_ns_median"`
	MarshalNSMedian  int64    `json:"marshal_ns_median"`
}

type usageInvariance struct {
	FullBytesAtID7  int     `json:"full_bytes_at_id7"`
	Used3RenderNS    int64   `json:"used3_label_render_ns_median"`
	Used40RenderNS  int64   `json:"used40_label_render_ns_median"`
	NSRatio         float64 `json:"ns_ratio_used3_over_used40"`
	Note            string  `json:"note"`
}

type measureResult struct {
	GoVersion        string          `json:"go_version"`
	Seed             int64           `json:"seed"`
	ItemPool         int             `json:"item_pool"`
	CatalogFields    int             `json:"catalog_fields"`
	CommonFields     []string        `json:"common_fields"`
	BudgetBytes      int             `json:"budget_bytes"`
	EqualWeightCurve []equalPoint    `json:"equal_weight_curve"`
	RealisticCurve   []curvePoint    `json:"realistic_curve"`
	SubsetCurve      []subsetPoint   `json:"subset_curve"`
	FieldWeights     []fieldWeight   `json:"field_weights"`
	Groups           []groupMeasure  `json:"groups"`
	UsageInvariance  usageInvariance `json:"usage_invariance"`
}

// ---- 计时工具 ----

func medianPerOp(fn func(), rounds, iters int) int64 {
	for i := 0; i < 60; i++ {
		fn()
	}
	samples := make([]int64, 0, rounds)
	for r := 0; r < rounds; r++ {
		start := time.Now()
		for i := 0; i < iters; i++ {
			fn()
		}
		samples = append(samples, time.Since(start).Nanoseconds()/int64(iters))
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	return samples[len(samples)/2]
}

func gzipLen(b []byte) int {
	gz, err := detail.GzipBytes(b)
	if err != nil {
		panic(err)
	}
	return len(gz)
}

// ---- measure ----

func runMeasure(dir string) error {
	cat := detail.Cat
	res := measureResult{
		GoVersion:     runtime.Version(),
		Seed:          cat.Seed,
		ItemPool:      itemPool,
		CatalogFields: len(cat.Fields),
		CommonFields:  cat.CommonKeys(),
		BudgetBytes:   cat.BudgetBytes,
	}

	// 1) 等宽受控曲线：n 个同宽字段，验证 bytes 对 n 严格线性（每字段边际恒定）。
	for n := 0; n <= 40; n++ {
		m := map[string]any{}
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("field_%02d", i)] = strings.Repeat("x", 12)
		}
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		res.EqualWeightCurve = append(res.EqualWeightCurve, equalPoint{N: n, Bytes: len(b)})
	}

	// 2) 真实目录的前缀累积曲线（按 catalog 声明顺序，含末尾重型 items）。
	all := cat.AllKeys()
	for n := 1; n <= len(all); n++ {
		keys := all[:n]
		b, err := detail.Render(1, keys)
		if err != nil {
			return err
		}
		m := detail.BuildSelected(1, keys)
		renderNS := medianPerOp(func() { _, _ = detail.Render(1, keys) }, 3, 300)
		marshalNS := medianPerOp(func() { _, _ = json.Marshal(m) }, 3, 300)
		res.RealisticCurve = append(res.RealisticCurve, curvePoint{
			N: n, Bytes: len(b), GzipBytes: gzipLen(b),
			RenderNSMedian: renderNS, MarshalNSMedian: marshalNS,
		})
	}

	// 3) 随机子集曲线：每个 n 抽 120 个不同字段组合实际渲染，
	//    期望大小 = 信封 + n × 平均字段贡献，证明“平均开销与字段数成正比、与具体哪些字段无关”。
	for n := 1; n <= 40; n++ {
		var sum float64
		minB, maxB := 1<<30, 0
		trials := 120
		for t := 0; t < trials; t++ {
			rng := rand.New(rand.NewSource(cat.Seed + int64(n)*100000 + int64(t)*7919))
			idx := rng.Perm(40)[:n]
			sort.Ints(idx)
			keys := make([]string, n)
			for i, fi := range idx {
				keys[i] = all[fi]
			}
			b, err := detail.Render(1, keys)
			if err != nil {
				return err
			}
			l := len(b)
			sum += float64(l)
			if l < minB {
				minB = l
			}
			if l > maxB {
				maxB = l
			}
		}
		res.SubsetCurve = append(res.SubsetCurve, subsetPoint{
			N: n, MeanBytes: sum / float64(trials), MinBytes: minB, MaxBytes: maxB,
		})
	}

	// 4) 每个字段的平均序列化贡献（在 1..200 订单池上统计单字段渲染长度减花括号）。
	for _, f := range cat.Fields {
		var sum int64
		minE, maxE := 1<<30, 0
		for id := 1; id <= itemPool; id++ {
			b, err := detail.Render(id, []string{f.Key})
			if err != nil {
				return err
			}
			entry := len(b) - 2 // 去掉 {} 信封，剩 `"key":value`
			sum += int64(entry)
			if entry < minE {
				minE = entry
			}
			if entry > maxE {
				maxE = entry
			}
		}
		res.FieldWeights = append(res.FieldWeights, fieldWeight{
			Key: f.Key, MeanEntryBytes: float64(sum) / itemPool,
			MinEntryBytes: minE, MaxEntryBytes: maxE,
		})
	}

	// 5) 四组：参考订单 id=1 与 200 订单池均值 + 序列化/端到端中位耗时。
	for _, g := range cat.Groups {
		keys := append([]string(nil), g.Fields...)
		ref, err := detail.Render(1, keys)
		if err != nil {
			return err
		}
		var sumB, sumGZ int64
		for id := 1; id <= itemPool; id++ {
			b, err := detail.Render(id, keys)
			if err != nil {
				return err
			}
			sumB += int64(len(b))
			sumGZ += int64(gzipLen(b))
		}
		m := detail.BuildSelected(7, keys)
		gm := groupMeasure{
			ID: g.ID, Name: g.Name, View: g.View, FieldCount: g.FieldCount, Fields: keys,
			RefBytes:         len(ref),
			RefGzipBytes:    gzipLen(ref),
			MeanBytes:        float64(sumB) / itemPool,
			MeanGzipBytes:    float64(sumGZ) / itemPool,
			RenderNSMedian:   medianPerOp(func() { _, _ = detail.Render(7, keys) }, 5, 1000),
			MarshalNSMedian:  medianPerOp(func() { _, _ = json.Marshal(m) }, 5, 1000),
		}
		res.Groups = append(res.Groups, gm)
	}

	// 6) 用量无关性：旧的写死全量路径没有“用量”输入；
	//    给同一全量渲染贴 used=3 / used=40 两个标签，输出字节相同、耗时同分布。
	full7, _ := detail.RenderFull(7)
	ns3 := medianPerOp(func() { _, _ = detail.RenderFull(7) }, 5, 2000)
	ns40 := medianPerOp(func() { _, _ = detail.RenderFull(7) }, 5, 2000)
	res.UsageInvariance = usageInvariance{
		FullBytesAtID7:  len(full7),
		Used3RenderNS:  ns3,
		Used40RenderNS: ns40,
		NSRatio:        float64(ns3) / float64(ns40),
		Note:           "两个标签执行同一条 40 字段全量渲染；服务端成本只由写死的字段数 40 决定，与客户端实际消费 3 个还是 40 个无关。",
	}

	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(dir+"/go_measure.json", out, 0o644); err != nil {
		return err
	}
	fmt.Printf("measure OK: %s/go_measure.json (%d fields, %d groups)\n", dir, len(cat.Fields), len(cat.Groups))
	return nil
}

// ---- replay（网关式访问日志） ----

type gatewayRecord struct {
	TS         string   `json:"ts"`
	RequestID  int      `json:"request_id"`
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Query      string   `json:"query"`
	Group      string   `json:"group"`
	Profile    string   `json:"profile"`
	FieldCount int      `json:"field_count"`
	Fields     []string `json:"fields"`
	ItemID     int      `json:"item_id"`
	Tenant     string   `json:"tenant"`
	Status     int      `json:"status"`
	BodyBytes  int      `json:"body_bytes"`
	GzipBytes  int      `json:"gzip_bytes"`
	LatencyUS  int64    `json:"latency_us"`
}

func runReplay(dir string) error {
	app, err := api.New(api.Options{
		RatePerSec: 10000, // 探针回放 800 请求，放开令牌桶容量避免 429（上限校验允许到 10000）
		IdemTTL:    60,
		Tokens:     map[string]string{"t-demo": "acme"},
	})
	if err != nil {
		return err
	}
	app.Router.Add("GET", "/orders/:id/detail", detail.Handler())

	f, err := os.Create(dir + "/gateway_access.jsonl")
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)

	base := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	seq := 0
	for _, g := range detail.Cat.Groups {
		fieldList := strings.Join(g.Fields, ",")
		query := "fields=" + fieldList // 键均为 [a-z_]，无需转义；与 ?fields= 真实入口一致
		for id := 1; id <= itemPool; id++ {
			seq++
			req := &api.Req{
				Method: "GET",
				Path:   fmt.Sprintf("/orders/%d/detail?%s", id, query),
				Token:  "t-demo",
			}
			start := time.Now()
			resp := app.Serve(req)
			latency := time.Since(start).Microseconds()
			rec := gatewayRecord{
				TS:         base.Add(time.Duration(seq) * time.Millisecond).Format("2006-01-02T15:04:05.000Z"),
				RequestID:  seq,
				Method:     "GET",
				Path:       fmt.Sprintf("/orders/%d/detail", id),
				Query:      query,
				Group:      g.ID,
				Profile:    g.View,
				FieldCount: g.FieldCount,
				Fields:     append([]string(nil), g.Fields...),
				ItemID:     id,
				Tenant:     "acme",
				Status:     resp.Code,
				BodyBytes:  len(resp.Body),
				GzipBytes:  gzipLen(resp.Body),
				LatencyUS:  latency,
			}
			if err := enc.Encode(rec); err != nil {
				return err
			}
		}
	}
	fmt.Printf("replay OK: %s/gateway_access.jsonl (%d requests = 4 groups x %d items)\n", dir, seq, itemPool)
	return nil
}

func main() {
	mode := "all"
	dir := "artifacts"
	flag.StringVar(&dir, "dir", "artifacts", "输出目录")
	flag.Parse()
	if flag.NArg() > 0 {
		mode = flag.Arg(0)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir:", err)
		os.Exit(1)
	}
	switch mode {
	case "measure":
		if err := runMeasure(dir); err != nil {
			fmt.Fprintln(os.Stderr, "measure failed:", err)
			os.Exit(1)
		}
	case "replay":
		if err := runReplay(dir); err != nil {
			fmt.Fprintln(os.Stderr, "replay failed:", err)
			os.Exit(1)
		}
	case "all":
		if err := runMeasure(dir); err != nil {
			fmt.Fprintln(os.Stderr, "measure failed:", err)
			os.Exit(1)
		}
		if err := runReplay(dir); err != nil {
			fmt.Fprintln(os.Stderr, "replay failed:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q (want measure|replay|all)\n", mode)
		os.Exit(2)
	}
}
