package schedtz

import (
	"strings"
	"testing"
	"time"

	_ "time/tzdata" // 嵌入时区库，保证任意环境下 LoadLocation 可用
)

// 五个任务与 artifacts/config/schedules.json 保持同构（测试内联夹具，保证 make test 自包含）。
func fixtureTasks() []Task {
	return []Task{
		{ID: "daily-report", Name: "经营日报表", Grain: GrainDay, Cron: "0 2 * * *", Timezone: "Asia/Shanghai", BusinessTimezone: "Asia/Shanghai", ReportLagDays: 1, UTCConvertedCron: "0 18 * * *"},
		{ID: "daily-sales-summary", Name: "销售日报", Grain: GrainDay, Cron: "0 1 * * *", Timezone: "Asia/Shanghai", BusinessTimezone: "Asia/Shanghai", ReportLagDays: 1, UTCConvertedCron: "0 17 * * *"},
		{ID: "weekly-attendance", Name: "考勤周报", Grain: GrainWeek, Cron: "0 3 * * 1", Timezone: "Asia/Shanghai", BusinessTimezone: "Asia/Shanghai", UTCConvertedCron: "0 19 * * 0"},
		{ID: "weekly-inventory", Name: "库存周报", Grain: GrainWeek, Cron: "30 4 * * 6", Timezone: "Asia/Shanghai", BusinessTimezone: "Asia/Shanghai", UTCConvertedCron: "30 20 * * 5"},
		{ID: "monthly-billing", Name: "月度账单", Grain: GrainMonth, Cron: "0 5 1 * *", Timezone: "Asia/Shanghai", BusinessTimezone: "Asia/Shanghai"},
	}
}

// 审计标称日期 2026-11-20..2026-12-03（含两端，14 天）。
func horizonLabels(t *testing.T) []time.Time {
	t.Helper()
	from, err := DateLabel("2026-11-20")
	if err != nil {
		t.Fatal(err)
	}
	to, err := DateLabel("2026-12-03")
	if err != nil {
		t.Fatal(err)
	}
	var labels []time.Time
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		labels = append(labels, d)
	}
	if len(labels) != 14 {
		t.Fatalf("标称日期应为 14 天，实为 %d", len(labels))
	}
	return labels
}

// occurrencesOnLabels 在指定偏移时区下，枚举任务在全部标称日期上的触发。
func occurrencesOnLabels(t *testing.T, task Task, offsetHours int) []time.Time {
	t.Helper()
	cr, err := ParseCron(task.Cron)
	if err != nil {
		t.Fatalf("parse %s: %v", task.ID, err)
	}
	loc := FixedOffsetLoc(offsetHours)
	var got []time.Time
	for _, d := range horizonLabels(t) {
		y, m, day := d.Date()
		ds := time.Date(y, m, day, 0, 0, 0, 0, loc)
		de := ds.AddDate(0, 0, 1)
		got = append(got, cr.Occurrences(ds, de, loc)...)
	}
	return got
}

func TestCronMatcherKnownDates(t *testing.T) {
	cases := []struct {
		expr string
		date string
		want bool
	}{
		{"0 2 * * *", "2026-12-03", true},   // 每天
		{"0 3 * * 1", "2026-11-23", true},   // 周一
		{"0 3 * * 1", "2026-11-24", false},  // 周二
		{"30 4 * * 6", "2026-11-21", true},  // 周六
		{"30 4 * * 6", "2026-11-20", false}, // 周五
		{"0 5 1 * *", "2026-12-01", true},   // 月初
		{"0 5 1 * *", "2026-11-01", true},   // 11 月初（窗口外但匹配）
		{"0 5 1 * *", "2026-12-02", false},
		{"0 19 * * 0", "2026-11-22", true},  // UTC 换算后的周日
		{"0 19 * * 0", "2026-11-23", false}, // 周一 UTC 不匹配周日字段
	}
	for _, tc := range cases {
		cr, err := ParseCron(tc.expr)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.expr, err)
		}
		d, _ := time.ParseInLocation("2006-01-02", tc.date, time.UTC)
		got := cr.matchesDate(d.Year(), d.Month(), d.Day(), d.Weekday())
		if got != tc.want {
			t.Errorf("expr=%q date=%s matches=%v want %v", tc.expr, tc.date, got, tc.want)
		}
	}
}

// 证明一：同一条无时区表达式在 +8 与 +0 机器上的对应触发瞬间恰好相差 8 小时，
// 且五个任务全部满足（偏移跨度决定语义差异量）。
func TestNaiveExpressionSemanticsDifferByOffsetSpan(t *testing.T) {
	wantSlots := map[string]int{
		"daily-report": 14, "daily-sales-summary": 14,
		"weekly-attendance": 2, "weekly-inventory": 2, "monthly-billing": 1,
	}
	for _, task := range fixtureTasks() {
		sh := occurrencesOnLabels(t, task, 8)
		utc := occurrencesOnLabels(t, task, 0)
		if len(sh) != wantSlots[task.ID] || len(utc) != wantSlots[task.ID] {
			t.Fatalf("%s 槽位数异常 SH=%d UTC=%d want=%d", task.ID, len(sh), len(utc), wantSlots[task.ID])
		}
		if len(sh) != len(utc) {
			t.Fatalf("%s 两组条数不一致 %d vs %d", task.ID, len(sh), len(utc))
		}
		for i := range sh {
			gap := utc[i].Sub(sh[i]).Hours()
			if gap != 8 {
				t.Errorf("%s 第 %d 槽 +0 与 +8 触发差 = %.0fh，应为 8h（SH=%s UTC=%s）",
					task.ID, i, gap, sh[i].UTC().Format(time.RFC3339), utc[i].UTC().Format(time.RFC3339))
			}
		}
	}

	// 事故当夜槽位的逐字断言：daily-report 标称 2026-12-03。
	cr, _ := ParseCron("0 2 * * *")
	incident, _ := DateLabel("2026-12-03")
	dayStart := time.Date(incident.Year(), incident.Month(), incident.Day(), 0, 0, 0, 0, FixedOffsetLoc(8))
	shFire := cr.Occurrences(dayStart, dayStart.AddDate(0, 0, 1), FixedOffsetLoc(8))[0].UTC()
	utcDay := time.Date(incident.Year(), incident.Month(), incident.Day(), 0, 0, 0, 0, time.UTC)
	utcFire := cr.Occurrences(utcDay, utcDay.AddDate(0, 0, 1), time.UTC)[0].UTC()
	wantSH := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	wantUTC := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)
	if !shFire.Equal(wantSH) || !utcFire.Equal(wantUTC) {
		t.Fatalf("事故槽位错误 SH=%s( want %s) UTC=%s(want %s)", shFire, wantSH, utcFire, wantUTC)
	}
}

// 四组偏移 × 五任务的槽位键在跨组时必须对齐（同一名义槽 → 同一 SlotKey），
// 因此合并日志中每个逻辑槽恰好有 4 条触发记录。
func TestSlotKeysCollideAcrossOffsets(t *testing.T) {
	groups := []int{8, 0, 9, -8}
	for _, task := range fixtureTasks() {
		keysByGroup := map[int][]string{}
		for _, off := range groups {
			fires := occurrencesOnLabels(t, task, off)
			loc := FixedOffsetLoc(off)
			for _, f := range fires {
				keysByGroup[off] = append(keysByGroup[off], SlotKey(task.ID, task.Grain, f.In(loc)))
			}
		}
		base := keysByGroup[8]
		for _, off := range groups[1:] {
			if len(keysByGroup[off]) != len(base) {
				t.Fatalf("%s offset=%d 键数 %d != +8 的 %d", task.ID, off, len(keysByGroup[off]), len(base))
			}
			for i := range base {
				if keysByGroup[off][i] != base[i] {
					t.Fatalf("%s 槽位键不对齐: +8[%d]=%s offset=%d[%d]=%s",
						task.ID, i, base[i], off, i, keysByGroup[off][i])
				}
			}
		}
	}
}

// 偏移跨度律：1 小时步长扫描端点偏移带，额外重复触发点数恒等于跨度小时数；
// 四对端点 × 五任务全部成立。
func TestSpanLawExtraDuplicatesEqualSpan(t *testing.T) {
	pairs := [][2]int{{8, 0}, {8, 9}, {8, -8}, {9, -8}}
	// 每个任务取其第一个命中的标称日期作为扫描日。
	for _, task := range fixtureTasks() {
		cr, err := ParseCron(task.Cron)
		if err != nil {
			t.Fatal(err)
		}
		labels := horizonLabels(t)
		var scanDate time.Time
		for _, d := range labels {
			y, m, day := d.Date()
			if cr.matchesDate(y, m, day, d.Weekday()) {
				scanDate = d
				break
			}
		}
		if scanDate.IsZero() {
			t.Fatalf("%s  horizon 内无命中日", task.ID)
		}
		for _, p := range pairs {
			points, extra := SweepSpan(cr, scanDate, p[0], p[1])
			span := p[0] - p[1]
			if span < 0 {
				span = -span
			}
			if extra != span {
				t.Errorf("%s 对 %v: 额外重复点=%d 跨度=%d（points=%d）", task.ID, p, extra, span, len(points))
			}
			if len(points) != span+1 {
				t.Errorf("%s 对 %v: 扫描点数=%d 应为 span+1=%d", task.ID, p, len(points), span+1)
			}
			// 相邻采样点的 UTC 触发瞬间相差恰好 1 小时；偏移每增大 1h，
			// 同一墙钟槽位对应的 UTC 瞬间提前 1h（符号由方向决定，幅度为 1）。
			for i := 1; i < len(points); i++ {
				if gaps := points[i].FireUTC.Sub(points[i-1].FireUTC).Hours(); abs(gaps) != 1 {
					t.Errorf("%s 对 %v 采样间隔 %v..%v = %.1fh，幅度应为 1h", task.ID, p,
						points[i-1].OffsetHours, points[i].OffsetHours, gaps)
				}
			}
		}
	}
}

// 证明二：把解释时区显式统一为 UTC 后，无论机器原来的本地偏移是多少，
// 同一表达式的触发瞬间序列完全一致（语义收敛，时区诱导的重复消失）。
func TestUTCUnificationConvergesAllGroups(t *testing.T) {
	for _, task := range fixtureTasks() {
		// 显式声明 timezone=UTC：Occurrences 的 loc 由配置决定，与机器 TZ 无关。
		utcFires := occurrencesOnLabelsWithLoc(t, task, time.UTC)
		if len(utcFires) != wantSlotCount(task.ID) {
			t.Fatalf("%s UTC 槽位数=%d want %d", task.ID, len(utcFires), wantSlotCount(task.ID))
		}
		// 对照：若仍按机器本地时区解释，四个偏移给出 4 组互不相同的瞬间。
		naiveDistinct := map[int64]bool{}
		for _, off := range []int{8, 0, 9, -8} {
			for _, f := range occurrencesOnLabels(t, task, off) {
				naiveDistinct[f.UTC().Unix()] = true
			}
		}
		if len(naiveDistinct) != 4*len(utcFires) {
			t.Errorf("%s  naive 跨组不同瞬间数=%d，期望 4×%d=%d", task.ID, len(naiveDistinct), len(utcFires), 4*len(utcFires))
		}
	}
}

func wantSlotCount(id string) int {
	switch id {
	case "weekly-attendance", "weekly-inventory":
		return 2
	case "monthly-billing":
		return 1
	default:
		return 14
	}
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func occurrencesOnLabelsWithLoc(t *testing.T, task Task, loc *time.Location) []time.Time {
	t.Helper()
	cr, err := ParseCron(task.Cron)
	if err != nil {
		t.Fatal(err)
	}
	var got []time.Time
	for _, d := range horizonLabels(t) {
		y, m, day := d.Date()
		ds := time.Date(y, m, day, 0, 0, 0, 0, loc)
		got = append(got, cr.Occurrences(ds, ds.AddDate(0, 0, 1), loc)...)
	}
	return got
}

// 配置契约：必须显式声明时区的集合恰好是 5 个 day/week/month 任务；
// 缺 timezone 的日/周/月任务被 Validate 拒绝。
func TestConfigContractRequiredTZSet(t *testing.T) {
	cfg := &Config{
		Policy: Policy{TimezoneRequired: true, RequiredTimezoneForKinds: RequiredGrains},
		Tasks:  fixtureTasks(),
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法配置应通过校验: %v", err)
	}
	required := cfg.RequiredTZTasks()
	if len(required) != 5 {
		t.Fatalf("必须声明时区的任务集合大小=%d，应为 5", len(required))
	}
	ids := map[string]bool{}
	for _, tk := range required {
		if !MustDeclareTZ(tk.Grain) {
			t.Errorf("任务 %s grain=%s 不应在集合内", tk.ID, tk.Grain)
		}
		ids[tk.ID] = true
	}
	for _, want := range []string{"daily-report", "daily-sales-summary", "weekly-attendance", "weekly-inventory", "monthly-billing"} {
		if !ids[want] {
			t.Errorf("集合缺少 %s", want)
		}
	}

	bad := &Config{Tasks: []Task{
		{ID: "bad-daily", Grain: GrainDay, Cron: "0 2 * * *"},                  // 缺时区
		{ID: "ok-hourly", Grain: "hour", Cron: "*/5 * * * *", Timezone: "UTC"}, // 不在题目集合
	}}
	err := bad.Validate()
	if err == nil {
		t.Fatal("缺 timezone 的日任务应被拒绝")
	}
	if !strings.Contains(err.Error(), "bad-daily") {
		t.Fatalf("错误信息应点名 bad-daily，实为: %v", err)
	}
}

// 口径代价：时刻换算到 UTC 后仍按调度器时区做 D-1，报表日期相对正确业务口径前移一天。
func TestCaliberShiftOneDayEarlier(t *testing.T) {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("无 tzdata: %v", err)
	}
	// 事故槽：正确触发瞬间 2026-12-02T18:00Z（北京 12-03 02:00）。
	fire := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	correct := BusinessReportDate(fire, sh, 1) // 业务时区 D=12-03 → 12-02
	if want := "2026-12-02"; correct.Format("2006-01-02") != want {
		t.Fatalf("正确口径报表日=%s want %s", correct.Format("2006-01-02"), want)
	}
	// 错误迁移：UTC 换算表达式在同一瞬间触发，但按 UTC 日历日 D=12-02 再减 1。
	wrong := SchedulerZoneReportDate(fire, time.UTC, 1)
	if want := "2026-12-01"; wrong.Format("2006-01-02") != want {
		t.Fatalf("错误 UTC-减一口径报表日=%s want %s（应前移一天）", wrong.Format("2006-01-02"), want)
	}
	// 「前移一天」是日历标签之差：按各自时区的日期标签比较，恰为 1 个自然日。
	correctDay, _ := time.Parse("2006-01-02", correct.Format("2006-01-02"))
	wrongDay, _ := time.Parse("2006-01-02", wrong.Format("2006-01-02"))
	if diff := int(correctDay.Sub(wrongDay).Hours() / 24); diff != 1 {
		t.Fatalf("口径前移天数=%d，应为 1", diff)
	}
	// 正确修法：窗口始终按业务时区折算（即使调度解释统一为 UTC）。
	if got := BusinessReportDate(fire, sh, 1).Format("2006-01-02"); got != "2026-12-02" {
		t.Fatalf("业务时区折算应保住口径，实为 %s", got)
	}
}

// 时刻保持型 UTC 换算对前四个任务应与北京原槽位逐瞬间相等；
// 月任务因月末表达限制不提供换算（配置中为空）。
func TestUTCConvertedCronPreservesInstant(t *testing.T) {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("无 tzdata: %v", err)
	}
	// 取每个任务 horizon 内第一个北京槽位，比较原表达式@SH 与换算表达式@UTC 的触发集合。
	for _, task := range fixtureTasks() {
		if task.UTCConvertedCron == "" {
			if task.ID != "monthly-billing" {
				t.Errorf("%s 缺少 UTC 换算表达式", task.ID)
			}
			continue
		}
		orig, err := ParseCron(task.Cron)
		if err != nil {
			t.Fatal(err)
		}
		conv, err := ParseCron(task.UTCConvertedCron)
		if err != nil {
			t.Fatalf("%s 换算表达式非法 %q: %v", task.ID, task.UTCConvertedCron, err)
		}
		start := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
		end := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
		// 原表达式按业务时区解释，转 UTC 后比较。
		var origUTC []time.Time
		for _, f := range orig.Occurrences(start, end, sh) {
			origUTC = append(origUTC, f.UTC())
		}
		convUTC := conv.Occurrences(start, end, time.UTC)
		if len(origUTC) != len(convUTC) {
			t.Fatalf("%s 换算后条数 %d != 原 %d", task.ID, len(convUTC), len(origUTC))
		}
		for i := range origUTC {
			if !origUTC[i].Equal(convUTC[i]) {
				t.Fatalf("%s 第 %d 个瞬间未保持: orig=%s conv=%s", task.ID, i, origUTC[i], convUTC[i])
			}
		}
	}
}
