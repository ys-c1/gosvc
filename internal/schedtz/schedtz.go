// Package schedtz 把「无时区 cron 表达式在不同机器本地时区下语义分裂」这件事
// 变成可执行、可测试的机制：
//
//   - ParseCron / Cron.Occurrences：标准 5 字段 cron 的墙钟匹配，解释时区由调用方
//     显式传入（nil 才回退 time.Local，模拟「调度器按服务器本地时区解释」的事故状态）；
//   - Config/Validate：必须显式声明 timezone 的配置集合 = 所有 day/week/month 任务；
//   - SweepSpan：偏移跨度重复律的离散扫描证明（额外重复触发点 == 偏移跨度小时数）；
//   - BusinessReportDate / SchedulerZoneReportDate：报表口径（数据窗口）折算。
//
// 本包不依赖任何第三方模块，可被 cmd/tzexp 实验闸门与常驻单测共同调用。
package schedtz

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Grain 是调度触发粒度。
type Grain string

const (
	GrainDay   Grain = "day"   // 按日触发
	GrainWeek  Grain = "week"  // 按周触发
	GrainMonth Grain = "month" // 按月触发
)

// RequiredGrains 是题目规定的「必须显式声明时区」的粒度集合：
// 集合等于所有按日、周、月触发的任务。
var RequiredGrains = []Grain{GrainDay, GrainWeek, GrainMonth}

// MustDeclareTZ 报告某粒度是否落在必须显式声明时区的集合内。
func MustDeclareTZ(g Grain) bool {
	for _, k := range RequiredGrains {
		if g == k {
			return true
		}
	}
	return false
}

// Task 是一条调度任务配置。Timezone 为必填 IANA 时区名。
type Task struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Grain             Grain  `json:"grain"`
	Cron              string `json:"cron"`
	CronHuman         string `json:"cron_human,omitempty"`
	Timezone          string `json:"timezone"`
	BusinessTimezone  string `json:"business_timezone,omitempty"`
	ReportLagDays     int    `json:"report_lag_days,omitempty"`
	ReportWindow      string `json:"report_window,omitempty"`
	UTCConvertedCron  string `json:"utc_converted_cron,omitempty"`
	UTCConversionNote string `json:"utc_conversion_note,omitempty"`
	Enabled           bool   `json:"enabled"`
}

// Policy 是时区声明策略。
type Policy struct {
	TimezoneRequired         bool    `json:"timezone_required"`
	TimezoneFormat           string  `json:"timezone_format"`
	RequiredTimezoneForKinds []Grain `json:"required_timezone_for_kinds"`
	Rule                     string  `json:"rule,omitempty"`
	Note                     string  `json:"note,omitempty"`
}

// Config 是 schedules.json 的根结构。
type Config struct {
	Policy Policy `json:"policy"`
	Tasks  []Task `json:"tasks"`
}

// LoadConfig 从 JSON 文件读取调度配置。
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置 %s: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("解析配置 %s: %w", path, err)
	}
	return &c, nil
}

// Validate 执行配置契约校验：
//  1. 每条任务的 cron 可解析为 5 字段表达式；
//  2. 凡 grain ∈ {day,week,month} 的任务，timezone 必须非空且能被时区库加载；
//  3. 业务时区（若给出）同样必须可加载。
//
// 返回的错误会列出所有违规任务，便于发布闸门一次性拒绝。
func (c *Config) Validate() error {
	var problems []string
	ids := map[string]bool{}
	for i, t := range c.Tasks {
		if strings.TrimSpace(t.ID) == "" {
			problems = append(problems, fmt.Sprintf("tasks[%d] 缺少 id", i))
		} else if ids[t.ID] {
			problems = append(problems, fmt.Sprintf("任务 id 重复: %s", t.ID))
		}
		ids[t.ID] = true

		if _, err := ParseCron(t.Cron); err != nil {
			problems = append(problems, fmt.Sprintf("任务 %s cron 非法: %v", t.ID, err))
		}
		if MustDeclareTZ(t.Grain) {
			if strings.TrimSpace(t.Timezone) == "" {
				problems = append(problems, fmt.Sprintf("任务 %s（grain=%s）未显式声明 timezone，违反日/周/月任务必填契约", t.ID, t.Grain))
				continue
			}
			if _, err := time.LoadLocation(t.Timezone); err != nil {
				problems = append(problems, fmt.Sprintf("任务 %s timezone 无法加载 %q: %v", t.ID, t.Timezone, err))
			}
			if t.BusinessTimezone != "" {
				if _, err := time.LoadLocation(t.BusinessTimezone); err != nil {
					problems = append(problems, fmt.Sprintf("任务 %s business_timezone 无法加载 %q: %v", t.ID, t.BusinessTimezone, err))
				}
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("调度配置校验失败:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// RequiredTZTasks 返回配置中「必须显式声明时区」的任务集合
// （grain ∈ day/week/month 且已声明 timezone）。
func (c *Config) RequiredTZTasks() []Task {
	var out []Task
	for _, t := range c.Tasks {
		if MustDeclareTZ(t.Grain) && strings.TrimSpace(t.Timezone) != "" {
			out = append(out, t)
		}
	}
	return out
}

// Cron 是解析后的 5 字段 cron 表达式。字段约定：
// 分 0-59；时 0-23；日 1-31；月 1-12；周 0-7（0 与 7 均为周日，
// 与 Go time.Weekday 的 Sunday=0..Saturday=6 直接对齐）。
type Cron struct {
	Raw           string
	Minute        map[int]bool
	Hour          map[int]bool
	Dom           map[int]bool
	Month         map[int]bool
	Dow           map[int]bool
	domRestricted bool
	dowRestricted bool
}

// ParseCron 解析标准 5 字段 cron，支持 *、整数、a-b、a,b、*/n 与 a-b/n。
func ParseCron(expr string) (*Cron, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式需要 5 个字段（分 时 日 月 周），得到 %d: %q", len(fields), expr)
	}
	c := &Cron{
		Raw:    expr,
		Minute: map[int]bool{},
		Hour:   map[int]bool{},
		Dom:    map[int]bool{},
		Month:  map[int]bool{},
		Dow:    map[int]bool{},
	}
	var err error
	if c.Minute, err = parseField(fields[0], 0, 59, false); err != nil {
		return nil, fmt.Errorf("分字段 %q: %w", fields[0], err)
	}
	if c.Hour, err = parseField(fields[1], 0, 23, false); err != nil {
		return nil, fmt.Errorf("时字段 %q: %w", fields[1], err)
	}
	if c.Dom, err = parseField(fields[2], 1, 31, true); err != nil {
		return nil, fmt.Errorf("日字段 %q: %w", fields[2], err)
	}
	if c.Month, err = parseField(fields[3], 1, 12, false); err != nil {
		return nil, fmt.Errorf("月字段 %q: %w", fields[3], err)
	}
	if c.Dow, err = parseDow(fields[4]); err != nil {
		return nil, fmt.Errorf("周字段 %q: %w", fields[4], err)
	}
	c.domRestricted = fields[2] != "*"
	c.dowRestricted = fields[4] != "*"
	return c, nil
}

func parseDow(raw string) (map[int]bool, error) {
	set, err := parseField(raw, 0, 7, true)
	if err != nil {
		return nil, err
	}
	// 7 == 周日，归一到 0。
	if set[7] {
		set[0] = true
		delete(set, 7)
	}
	return set, nil
}

// parseField 解析单个 cron 字段到值集合。starOnly 由调用方需要时另行判断；
// 这里通过返回的集合表达匹配值。
func parseField(raw string, lo, hi int, _ bool) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		step := 1
		rangePart := part
		if i := strings.Index(part, "/"); i >= 0 {
			rangePart = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("非法步长 %q", part)
			}
			step = n
		}
		var from, to int
		switch {
		case rangePart == "*" || rangePart == "":
			from, to = lo, hi
		case strings.Contains(rangePart, "-"):
			dash := strings.SplitN(rangePart, "-", 2)
			a, err1 := strconv.Atoi(dash[0])
			b, err2 := strconv.Atoi(dash[1])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("非法区间 %q", part)
			}
			from, to = a, b
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return nil, fmt.Errorf("非法数值 %q", part)
			}
			from, to = v, v
		}
		if from < lo || to > hi || from > to {
			return nil, fmt.Errorf("值越界 %q（允许 %d..%d）", part, lo, hi)
		}
		for v := from; v <= to; v += step {
			out[v] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("空字段 %q", raw)
	}
	return out, nil
}

// matchesDate 实现 cron 的日/周组合语义：当日与周字段都受限时取 OR，
// 仅其一时按受限者匹配，都是 * 时任意日期。
func (c *Cron) matchesDate(y int, m time.Month, day int, wd time.Weekday) bool {
	if !c.Month[int(m)] {
		return false
	}
	domOK := c.Dom[day]
	dowOK := c.Dow[int(wd)]
	switch {
	case c.domRestricted && c.dowRestricted:
		return domOK || dowOK
	case c.domRestricted:
		return domOK
	case c.dowRestricted:
		return dowOK
	default:
		return true
	}
}

// MatchesDate 导出 matchesDate，供外部实验程序在不枚举全天触发的情况下
// 判断某个公历日是否命中日期字段（日/周组合语义一致）。
func (c *Cron) MatchesDate(y int, m time.Month, day int, wd time.Weekday) bool {
	return c.matchesDate(y, m, day, wd)
}

// Occurrences 返回半开区间 [start,end) 内的全部触发瞬间。
// 表达式的墙钟字段在 loc 中解释；loc 为 nil 时使用 time.Local
// （即事故中「调度器按服务器本地时区解释」的语义）。
//
// 实现按本地日历日枚举，再枚举字段命中的时/分组合，窗口长度与任务规模都很小，
// 且语义直白、便于独立预言机对照。
func (c *Cron) Occurrences(start, end time.Time, loc *time.Location) []time.Time {
	if loc == nil {
		loc = time.Local
	}
	if !end.After(start) {
		return nil
	}
	var out []time.Time
	sLocal := start.In(loc)
	day := time.Date(sLocal.Year(), sLocal.Month(), sLocal.Day(), 0, 0, 0, 0, loc)
	for guard := 0; day.Before(end) && guard < 36600; guard++ {
		y, m, d := day.Date()
		if c.matchesDate(y, m, d, day.Weekday()) {
			hours := sortedKeys(c.Hour)
			mins := sortedKeys(c.Minute)
			for _, h := range hours {
				for _, min := range mins {
					fire := time.Date(y, m, d, h, min, 0, 0, loc)
					if !fire.Before(start) && fire.Before(end) {
						out = append(out, fire)
					}
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func sortedKeys(m map[int]bool) []int {
	ks := make([]int, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Ints(ks)
	return ks
}

// FixedOffsetLoc 返回固定 UTC 偏移的时区（offsetHours 可为负）。
func FixedOffsetLoc(offsetHours int) *time.Location {
	return time.FixedZone(fmt.Sprintf("UTC%+d", offsetHours), offsetHours*3600)
}

// DateLabel 是审计标称日期（YYYY-MM-DD）的锚点，取该日 00:00 的 UTC 表示，
// 仅用于取年月日分量；实际构造触发时刻时会落到目标 loc。
func DateLabel(s string) (time.Time, error) {
	return time.ParseInLocation("2006-01-02", s, time.UTC)
}

// SlotKey 把一次墙钟触发归并到「逻辑业务槽位」：
//   - day：触发所在本地日历日；
//   - week：触发所在周的周一日期（周一为周首）；
//   - month：触发所在年月。
//
// 同一任务在不同偏移机器上、同一标称墙钟日期的触发会得到相同 SlotKey，
// 这正是跨时区日志去重/对账的连接键。
func SlotKey(taskID string, g Grain, localFire time.Time) string {
	y, m, d := localFire.Date()
	switch g {
	case GrainDay:
		return fmt.Sprintf("%s-%04d-%02d-%02d", taskID, y, int(m), d)
	case GrainWeek:
		// Go Weekday: Sunday=0；把周一映射为 0。
		mondayOffset := (int(localFire.Weekday()) + 6) % 7
		mon := localFire.AddDate(0, 0, -mondayOffset)
		my, mm, md := mon.Date()
		return fmt.Sprintf("%s-wk-%04d-%02d-%02d", taskID, my, int(mm), md)
	case GrainMonth:
		return fmt.Sprintf("%s-%04d-%02d", taskID, y, int(m))
	default:
		return fmt.Sprintf("%s-%04d-%02d-%02d", taskID, y, int(m), d)
	}
}

// BusinessReportDate 是正确报表口径：触发绝对瞬间按业务时区折算到日历日 D，
// 数据日期 = D - lagDays（日报 lag=1，即凌晨跑昨日数据）。返回业务时区当日 00:00。
func BusinessReportDate(fire time.Time, bizLoc *time.Location, lagDays int) time.Time {
	d := fire.In(bizLoc)
	midnight := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, bizLoc)
	return midnight.AddDate(0, 0, -lagDays)
}

// SchedulerZoneReportDate 是迁移中常见的错误口径：直接按调度器解释时区
// （例如统一后的 UTC）的触发日历日做 D-lag。
func SchedulerZoneReportDate(fire time.Time, schedLoc *time.Location, lagDays int) time.Time {
	d := fire.In(schedLoc)
	midnight := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, schedLoc)
	return midnight.AddDate(0, 0, -lagDays)
}

// SweepPoint 是偏移扫描的一个采样点。
type SweepPoint struct {
	OffsetHours int       `json:"offset_hours"`
	FireUTC     time.Time `json:"fire_utc"`
}

// SweepSpan 在整数小时偏移带 [lo,hi]（含端点，步长 1 小时）上，用固定偏移时区
// 解释同一条 cron 在 nominalDate 当日的槽位，返回每个偏移对应的触发瞬间。
//
// 律：偏移跨度 span = |hi-lo| 小时；采样点数 = span+1；
// 相对于单一正确偏移的基准触发，额外的重复触发点 = 点数-1 = span。
// 这就是「重复次数等于时区偏移跨度」的离散可证形式；连续形式则是
// 同一逻辑槽在两台机器上的实际触发时刻之差恒等于偏移跨度。
func SweepSpan(c *Cron, nominalDate time.Time, lo, hi int) ([]SweepPoint, int) {
	if lo > hi {
		lo, hi = hi, lo
	}
	var points []SweepPoint
	for o := lo; o <= hi; o++ {
		loc := FixedOffsetLoc(o)
		y, m, d := nominalDate.Date()
		dayStart := time.Date(y, m, d, 0, 0, 0, 0, loc)
		dayEnd := dayStart.AddDate(0, 0, 1)
		fires := c.Occurrences(dayStart, dayEnd, loc)
		if len(fires) == 0 {
			// 扫描日不匹配（理论上调用方应传入命中日）；记零值以便闸门暴露。
			points = append(points, SweepPoint{OffsetHours: o, FireUTC: time.Time{}})
			continue
		}
		points = append(points, SweepPoint{OffsetHours: o, FireUTC: fires[0].UTC()})
	}
	return points, len(points) - 1
}

// FormatUTC 是 time.Time 的统一 RFC3339 UTC 输出。
func FormatUTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }
