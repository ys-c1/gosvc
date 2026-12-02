// Package startup 建模"容器同启、定时任务先跑"的启动顺序问题：
// 无启动依赖时的首次失败率、等待依赖就绪的代价，以及启动探活条件集合。
package startup

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"
)

// Dep 是一个强依赖。Duration 是容器拉起后它从开始启动到就绪的耗时。
type Dep struct {
	Name     string
	Duration time.Duration
}

// Group 是一组同启的强依赖，用于对照不同的耗时组合。
type Group struct {
	Name string
	Deps []Dep
}

// ReadyAt 返回最慢强依赖的就绪时刻，即全部条件满足的时刻。
func (g Group) ReadyAt() time.Duration {
	var ready time.Duration
	for _, d := range g.Deps {
		if d.Duration > ready {
			ready = d.Duration
		}
	}
	return ready
}

// Boot 是一次启动的观测结果。
type Boot struct {
	FireAt      time.Duration // 任务首次触发时刻
	Deps        []Dep
	ReadyAt     time.Duration // 最慢依赖就绪时刻
	Failed      bool
	Failing     []string // 触发时尚未就绪的条件（依赖名）
	FirstFailed string   // 按声明顺序第一个未就绪的条件
	RanAt       time.Duration
	AddedDelay  time.Duration
}

// Evaluate 模拟无启动依赖：任务到点就执行，只检查触发时各强依赖是否就绪。
// 任一强依赖未就绪，这次执行即失败。
func Evaluate(deps []Dep, fireAt time.Duration) Boot {
	b := Boot{FireAt: fireAt, Deps: deps, RanAt: fireAt, ReadyAt: readyAt(deps)}
	for _, d := range deps {
		if d.Duration > fireAt {
			b.Failing = append(b.Failing, d.Name)
			if b.FirstFailed == "" {
				b.FirstFailed = d.Name
			}
		}
	}
	b.Failed = len(b.Failing) > 0
	return b
}

// EvaluateGated 模拟等待依赖就绪：任务最早在 max(首次触发, 最慢依赖就绪) 执行。
// 条件全部满足才放行，因此不会失败。
func EvaluateGated(deps []Dep, fireAt time.Duration) Boot {
	ready := readyAt(deps)
	ran := fireAt
	if ready > ran {
		ran = ready
	}
	return Boot{
		FireAt:     fireAt,
		Deps:       deps,
		ReadyAt:    ready,
		RanAt:      ran,
		AddedDelay: ran - fireAt,
	}
}

func readyAt(deps []Dep) time.Duration {
	var ready time.Duration
	for _, d := range deps {
		if d.Duration > ready {
			ready = d.Duration
		}
	}
	return ready
}

// Options 是仿真参数。
type Options struct {
	FireWindow time.Duration // 首次触发时刻在 [0, FireWindow) 上均匀分布
	Trials     int
	Seed       int64
	SpotFire   time.Duration // 启动日志抽检使用的首次触发时刻
}

// DefaultOptions 返回默认仿真参数。默认假设任务周期 180 秒，
// 容器落在周期内的位置随机，因此首次触发时刻在 [0, 180s) 上均匀分布。
func DefaultOptions() Options {
	return Options{
		FireWindow: 180 * time.Second,
		Trials:     50000,
		Seed:       20261203,
		SpotFire:   6 * time.Second,
	}
}

// ExampleGroups 是四组对照用的强依赖耗时组合：每组三个强依赖，
// 耗时仅取 5s 与 90s 两种示例值，覆盖最慢依赖相同但快依赖个数不同的情况。
func ExampleGroups() []Group {
	fast := func(name string) Dep { return Dep{Name: name, Duration: 5 * time.Second} }
	slow := func(name string) Dep { return Dep{Name: name, Duration: 90 * time.Second} }
	return []Group{
		{Name: "G1 全快 5s×3", Deps: []Dep{fast("db"), fast("cache"), fast("queue")}},
		{Name: "G2 全慢 90s×3", Deps: []Dep{slow("db"), slow("cache"), slow("queue")}},
		{Name: "G3 两快一慢", Deps: []Dep{fast("db"), fast("cache"), slow("queue")}},
		{Name: "G4 一快两慢", Deps: []Dep{fast("db"), slow("cache"), slow("queue")}},
	}
}

func (o Options) withDefaults() Options {
	def := DefaultOptions()
	if o.FireWindow <= 0 {
		o.FireWindow = def.FireWindow
	}
	if o.Trials <= 0 {
		o.Trials = def.Trials
	}
	if o.Seed == 0 {
		o.Seed = def.Seed
	}
	if o.SpotFire < 0 {
		o.SpotFire = def.SpotFire
	}
	return o
}

// DepStat 是单个强依赖条件的统计。
type DepStat struct {
	Name           string
	Duration       time.Duration
	FalseAtFire    int     // 触发时该条件未就绪的启动次数
	ObservedShare  float64 // 该条件占全部未就绪条件的比例
	PredictedShare float64
	ShareDeviation float64 // ObservedShare - PredictedShare
}

// GroupStat 是一组依赖的统计。
type GroupStat struct {
	Group                   Group
	Trials                  int
	FirstFailures           int
	ObservedRate            float64
	PredictedRate           float64
	RateDeviation           float64
	Deps                    []DepStat
	GatedFailures           int
	GatedReadyAt            time.Duration // 等待方案的就绪时刻 = 最慢依赖
	GatedMeanAdded          time.Duration // 全部启动上的平均额外等待
	GatedMeanAddedOnFailure time.Duration // 仅原会失败的启动上的平均额外等待
	GatedMaxAdded           time.Duration
	SpotBoot                Boot
	SpotGated               Boot
}

// Report 是四组对照实验的结果。
type Report struct {
	Options Options
	Groups  []GroupStat
}

// Run 对每组依赖做 Trials 次启动仿真，并计算理论值与实测值。
//
// 理论值：首次触发 F ~ U[0, W)，依赖耗时 d_i 固定。首次执行失败当且仅当
// 存在 i 使 d_i > F，即 max_i d_i > F，故
//
//	P(失败) = min(1, max_i d_i / W)
//
// 单条件未就绪概率为 min(1, d_i / W)。失败明细里的“占比”指某条件在
// 全部未就绪条件计数中的份额，理论值为 min(1,d_i/W) / Σ_j min(1,d_j/W)，
// 与首次失败率是两个不同的量。
func Run(groups []Group, opt Options) Report {
	opt = opt.withDefaults()
	rng := rand.New(rand.NewSource(opt.Seed))
	report := Report{Options: opt}

	for _, g := range groups {
		gs := GroupStat{
			Group:        g,
			Trials:       opt.Trials,
			GatedReadyAt: g.ReadyAt(),
		}
		gs.PredictedRate = clamp01(float64(g.ReadyAt()) / float64(opt.FireWindow))

		depStats := make([]DepStat, len(g.Deps))
		var predictedSum float64
		for i, d := range g.Deps {
			depStats[i] = DepStat{Name: d.Name, Duration: d.Duration}
			predictedSum += clamp01(float64(d.Duration) / float64(opt.FireWindow))
		}

		var addedSum time.Duration
		var delaySum time.Duration
		var falseTotal int
		for t := 0; t < opt.Trials; t++ {
			fireAt := time.Duration(rng.Float64() * float64(opt.FireWindow))
			boot := Evaluate(g.Deps, fireAt)
			gated := EvaluateGated(g.Deps, fireAt)

			if boot.Failed {
				gs.FirstFailures++
			}
			if gated.Failed {
				gs.GatedFailures++
			}
			addedSum += gated.AddedDelay
			if boot.Failed {
				delaySum += gated.AddedDelay
			}
			if gated.AddedDelay > gs.GatedMaxAdded {
				gs.GatedMaxAdded = gated.AddedDelay
			}
			for i, d := range g.Deps {
				if d.Duration > fireAt {
					depStats[i].FalseAtFire++
					falseTotal++
				}
			}
		}

		gs.ObservedRate = float64(gs.FirstFailures) / float64(opt.Trials)
		gs.RateDeviation = gs.ObservedRate - gs.PredictedRate
		gs.GatedMeanAdded = addedSum / time.Duration(opt.Trials)
		if gs.FirstFailures > 0 {
			gs.GatedMeanAddedOnFailure = delaySum / time.Duration(gs.FirstFailures)
		}

		for i := range depStats {
			if falseTotal > 0 {
				depStats[i].ObservedShare = float64(depStats[i].FalseAtFire) / float64(falseTotal)
			}
			if predictedSum > 0 {
				depStats[i].PredictedShare = clamp01(float64(depStats[i].Duration)/float64(opt.FireWindow)) / predictedSum
			}
			depStats[i].ShareDeviation = depStats[i].ObservedShare - depStats[i].PredictedShare
		}
		gs.Deps = depStats

		gs.SpotBoot = Evaluate(g.Deps, opt.SpotFire)
		gs.SpotGated = EvaluateGated(g.Deps, opt.SpotFire)
		report.Groups = append(report.Groups, gs)
	}
	return report
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Probe 探测一个依赖是否就绪；返回 nil 表示就绪。
type Probe func(ctx context.Context) error

// StrongDep 是一个强依赖及其探活方式。
type StrongDep struct {
	Name  string
	Probe Probe
}

// Condition 是启动探活条件集合中的一条，与一个强依赖一一对应。
type Condition struct {
	Dep   string
	Probe Probe
}

// Gate 在放行任务前等待全部强依赖条件成立。
// 它只接受强依赖，因此条件数恒等于强依赖个数。
type Gate struct {
	conditions   []Condition
	ProbeTimeout time.Duration
	PollInterval time.Duration
}

// NewGate 由强依赖列表建启动闸门。每条强依赖恰好产生一条条件；
// 弱依赖不应传入（弱依赖不参与启动顺序约束）。
func NewGate(strong []StrongDep) (*Gate, error) {
	if len(strong) == 0 {
		return nil, errors.New("启动探活至少需要一个强依赖条件")
	}
	seen := make(map[string]bool, len(strong))
	conds := make([]Condition, 0, len(strong))
	for _, d := range strong {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			return nil, errors.New("强依赖名为空")
		}
		if seen[name] {
			return nil, fmt.Errorf("强依赖重复: %s", name)
		}
		if d.Probe == nil {
			return nil, fmt.Errorf("强依赖 %s 缺少探活", name)
		}
		seen[name] = true
		conds = append(conds, Condition{Dep: name, Probe: d.Probe})
	}
	return &Gate{
		conditions:   conds,
		ProbeTimeout: time.Second,
		PollInterval: 100 * time.Millisecond,
	}, nil
}

// Conditions 返回条件集合的副本，顺序与强依赖声明顺序一致。
func (g *Gate) Conditions() []Condition {
	out := make([]Condition, len(g.conditions))
	copy(out, g.conditions)
	return out
}

// Count 返回条件数，恒等于强依赖个数。
func (g *Gate) Count() int { return len(g.conditions) }

// Pending 并发跑一轮探活，按声明顺序返回尚未就绪的依赖名。
func (g *Gate) Pending(ctx context.Context) []string {
	errs := make([]error, len(g.conditions))
	var wg sync.WaitGroup
	for i := range g.conditions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = g.probe(ctx, g.conditions[i].Probe)
		}(i)
	}
	wg.Wait()

	pending := make([]string, 0, len(errs))
	for i, err := range errs {
		if err != nil {
			pending = append(pending, g.conditions[i].Dep)
		}
	}
	return pending
}

// Wait 反复探活直到全部条件成立。ctx 到期仍不成立则返回错误并列出未就绪条件。
func (g *Gate) Wait(ctx context.Context) error {
	interval := g.PollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	for {
		pending := g.Pending(ctx)
		if len(pending) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("启动探活未通过: %w；未就绪=%s", err, strings.Join(pending, ","))
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("启动探活未通过: %w；未就绪=%s", ctx.Err(), strings.Join(pending, ","))
		case <-timer.C:
		}
	}
}

func (g *Gate) probe(ctx context.Context, p Probe) error {
	if g.ProbeTimeout <= 0 {
		return p(ctx)
	}
	cctx, cancel := context.WithTimeout(ctx, g.ProbeTimeout)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- p(cctx) }()
	select {
	case err := <-done:
		return err
	case <-cctx.Done():
		return cctx.Err()
	}
}

// String 输出可读报告：四组首次失败率、失败明细与启动日志抽检。
func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 启动顺序实验报告\n\n")
	fmt.Fprintf(&b, "seed=%d trials=%d fire_window=%s spot_fire=%s\n\n",
		r.Options.Seed, r.Options.Trials, fmtDur(r.Options.FireWindow), fmtDur(r.Options.SpotFire))

	fmt.Fprintf(&b, "## 四组依赖的首次失败率\n\n")
	fmt.Fprintf(&b, "| 组 | 强依赖耗时 | 条件数 | 预测失败率 | 实测失败率 | 偏差 | 等待后失败 | 等待就绪 | 平均额外等待(失败启动) |\n")
	fmt.Fprintf(&b, "|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %+.2fpp | %d/%d | %s | %s |\n",
			g.Group.Name, fmtDeps(g.Group.Deps), len(g.Group.Deps),
			fmtPct(g.PredictedRate), fmtPct(g.ObservedRate), g.RateDeviation*100,
			g.GatedFailures, g.Trials, fmtDur(g.GatedReadyAt), fmtDur(g.GatedMeanAddedOnFailure))
	}

	fmt.Fprintf(&b, "\n## 失败明细（耗时 / 条件 / 占比偏差）\n\n")
	for _, g := range r.Groups {
		if g.FirstFailures == 0 {
			fmt.Fprintf(&b, "### %s：无失败\n\n", g.Group.Name)
			continue
		}
		fmt.Fprintf(&b, "### %s：%d/%d 次首次执行失败\n\n", g.Group.Name, g.FirstFailures, g.Trials)
		for _, d := range g.Deps {
			if d.FalseAtFire == 0 {
				continue
			}
			fmt.Fprintf(&b, "- 条件 `%s.ready`：耗时 %s，未就绪 %d 次，占比 %s，预测 %s，偏差 %+.2fpp\n",
				d.Name, fmtDur(d.Duration), d.FalseAtFire,
				fmtPct(d.ObservedShare), fmtPct(d.PredictedShare), d.ShareDeviation*100)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "## 启动日志抽检（首次触发=%s）\n\n", fmtDur(r.Options.SpotFire))
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "### %s\n\n```\n", g.Group.Name)
		b.WriteString(formatBootLog(g.SpotBoot, g.SpotGated))
		b.WriteString("```\n\n")
	}
	return b.String()
}

func formatBootLog(boot Boot, gated Boot) string {
	type event struct {
		at   time.Duration
		prio int
		text string
	}
	events := []event{{at: 0, prio: 0, text: "容器启动；强依赖: " + fmtDeps(boot.Deps)}}
	events = append(events, event{
		at: 0, prio: 1,
		text: fmt.Sprintf("任务已排定，首次触发=%s", fmtDur(boot.FireAt)),
	})
	for _, d := range boot.Deps {
		events = append(events, event{
			at: d.Duration, prio: 1,
			text: fmt.Sprintf("条件就绪: %s.ready", d.Name),
		})
	}
	if boot.Failed {
		parts := make([]string, 0, len(boot.Failing))
		for _, d := range boot.Deps {
			if d.Duration > boot.FireAt {
				parts = append(parts, fmt.Sprintf("%s.ready(还需%s)", d.Name, fmtDur(d.Duration-boot.FireAt)))
			}
		}
		events = append(events, event{
			at: boot.FireAt, prio: 2,
			text: fmt.Sprintf("任务执行: 失败；未就绪条件: %s", strings.Join(parts, ", ")),
		})
	} else {
		events = append(events, event{
			at: boot.FireAt, prio: 2,
			text: fmt.Sprintf("任务执行: 成功（%d 个条件全部就绪）", len(boot.Deps)),
		})
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		return events[i].prio < events[j].prio
	})

	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "t=%-9s %s\n", fmtDur(e.at), e.text)
	}
	if gated.Failed {
		fmt.Fprintf(&b, "等待方案: 仍失败（不应发生）\n")
	} else {
		fmt.Fprintf(&b, "等待方案: 条件于 %s 全部满足，任务于 %s 执行，额外等待 %s，失败 0 次\n",
			fmtDur(gated.ReadyAt), fmtDur(gated.RanAt), fmtDur(gated.AddedDelay))
	}
	return b.String()
}

func fmtDur(d time.Duration) string {
	return fmt.Sprintf("%.3fs", d.Seconds())
}

func fmtPct(v float64) string {
	return fmt.Sprintf("%.2f%%", v*100)
}

func fmtDeps(deps []Dep) string {
	parts := make([]string, len(deps))
	for i, d := range deps {
		parts[i] = fmt.Sprintf("%s(%s)", d.Name, fmtDur(d.Duration))
	}
	return strings.Join(parts, ", ")
}
