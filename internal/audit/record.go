package audit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// Record 是一条带事件时间与分级类型的审计记录，是热存、冷段、归档包的统一形态。
type Record struct {
	ID             string            `json:"id"`
	Time           time.Time         `json:"ts"`
	Kind           Kind              `json:"kind"`
	Actor          string            `json:"actor"`
	Action         string            `json:"action"`
	Target         string            `json:"target,omitempty"`
	Extra          map[string]string `json:"extra,omitempty"`
	ExportedBundle string            `json:"exported_bundle,omitempty"` // 已导出的归档包 ID；空表示尚未归档导出
}

// NewRecord 由旧的 Event 形态构造带分级与时间的 Record。
// at 为零值时取当前时间（UTC）。
func NewRecord(kind Kind, e Event, at time.Time) Record {
	if at.IsZero() {
		at = time.Now()
	}
	return Record{
		ID:     NewID(),
		Time:   at.UTC(),
		Kind:   kind,
		Actor:  e.Actor,
		Action: e.Action,
		Target: e.Target,
		Extra:  cloneStringMap(e.Extra),
	}
}

// NewID 生成审计记录 ID：时间前缀 + 随机后缀，按时间大致可排序且全局唯一。
func NewID() string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		// rand 失败在实践中不会发生；退化为时间戳仍保证进程内唯一。
		return fmt.Sprintf("aud-%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("aud-%d-%s", time.Now().UnixNano(), hex.EncodeToString(b[:]))
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
