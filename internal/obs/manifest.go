// Package obs 定义日志时间字段的时钟归属。
//
// 判据只有一条：一个时间字段只要会与另一台机器写出的时间字段
// 做比较、相减或排序，就必须来自统一时钟源；只在本机内做时长
// 计算的时间字段必须取单调时钟，不能取墙钟。
package obs

// ClockKind 是时间字段应取的时钟类型。
type ClockKind int

const (
	// ClockUnifiedWall 是跨机可比的墙钟，必须由同一时钟源校正。
	ClockUnifiedWall ClockKind = iota
	// ClockMonotonic 是本机单调时钟，只用于本机时长，不参与跨机比较。
	ClockMonotonic
)

func (k ClockKind) String() string {
	if k == ClockMonotonic {
		return "monotonic"
	}
	return "unified-wall"
}

// LogPoint 是一个会落盘或被采集的日志时间点。
type LogPoint struct {
	Field        string    // 日志字段名
	Machine      string    // 产生该字段的机器/角色
	CrossMachine bool      // 是否会被另一台机器读取并比较
	Clock        ClockKind // 应取的时钟
	CompareWith  string    // 跨机比较的另一侧字段，跨机时必填
	Note         string
}

// Points 是 gosvc 日志契约里的全部时间字段。
var Points = []LogPoint{
	// 网关侧：三个字段都会与应用/数据库的字段做跨机排序或相减。
	{Field: "gw.recv_at", Machine: "gw-1", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "app.accept_at", Note: "请求到达网关"},
	{Field: "gw.forward_at", Machine: "gw-1", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "app.accept_at", Note: "网关转发上游"},
	{Field: "gw.respond_at", Machine: "gw-1", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "app.end_at", Note: "网关收到响应"},

	// 应用侧：入口、开始处理、结束都与网关/数据库字段跨机比较。
	{Field: "app.accept_at", Machine: "app-*", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "gw.forward_at", Note: "应用接收请求"},
	{Field: "app.start_at", Machine: "app-*", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "gw.recv_at", Note: "应用开始处理"},
	{Field: "app.end_at", Machine: "app-*", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "gw.respond_at", Note: "应用处理结束"},

	// 数据库侧：事务边界会被应用与网关用来计算跨机耗时。
	{Field: "db.begin_at", Machine: "db-1", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "app.start_at", Note: "事务开始"},
	{Field: "db.commit_at", Machine: "db-1", CrossMachine: true, Clock: ClockUnifiedWall, CompareWith: "app.end_at", Note: "事务提交"},

	// 以下字段只在本机内做差，取单调时钟；它们不属于跨机可见集合。
	{Field: "app.local_elapsed", Machine: "app-*", CrossMachine: false, Clock: ClockMonotonic, Note: "应用本机处理时长"},
	{Field: "gw.local_elapsed", Machine: "gw-1", CrossMachine: false, Clock: ClockMonotonic, Note: "网关本机处理时长"},
	{Field: "db.local_elapsed", Machine: "db-1", CrossMachine: false, Clock: ClockMonotonic, Note: "数据库本机事务时长"},
	{Field: "app.gc_pause_total", Machine: "app-*", CrossMachine: false, Clock: ClockMonotonic, Note: "GC 累计暂停，计数型"},
}

// CrossMachineFields 返回必须取同一时钟源的日志点集合 S。
// 集合大小按定义等于跨机可见的时间字段数；新增字段只要标记
// CrossMachine 就会自动进入 S，不需要改调用方。
func CrossMachineFields() []LogPoint {
	var out []LogPoint
	for _, p := range Points {
		if p.CrossMachine {
			out = append(out, p)
		}
	}
	return out
}

// LocalFields 返回只在本机内使用的时间字段。
func LocalFields() []LogPoint {
	var out []LogPoint
	for _, p := range Points {
		if !p.CrossMachine {
			out = append(out, p)
		}
	}
	return out
}
