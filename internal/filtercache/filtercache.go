// Package filtercache 是商品筛选结果的进程内缓存，并记录逐条命中日志，
// 供命中率核对与“原始键 vs 规范化键”对照实验使用。
package filtercache

import (
	"fmt"
	"sync"

	"gosvc/internal/model"
)

// Event 是一次缓存访问的逐条日志。
type Event struct {
	Seq    int    // 访问序号
	Group  string // 访问组
	Query  string // 原始查询串
	Key    string // 实际使用的缓存键
	Hit    bool   // 是否命中
	Reason string // 不命中原因（命中时为空）
}

// Cache 是最简键值缓存：同键只回源一次，之后全部命中。
type Cache struct {
	mu    sync.Mutex
	store map[string]*model.Resp
	log   []Event
	seq   int
}

// New 建缓存。
func New() *Cache {
	return &Cache{store: map[string]*model.Resp{}}
}

// Get 按 key 取缓存；未命中时调用 fn 回源并回填。
// group/query 仅用于日志标注，不参与键的计算。
func (c *Cache) Get(group, query, key string, fn func() *model.Resp) (*model.Resp, bool) {
	c.mu.Lock()
	c.seq++
	seq := c.seq
	if resp, ok := c.store[key]; ok {
		c.log = append(c.log, Event{Seq: seq, Group: group, Query: query, Key: key, Hit: true})
		cp := *resp
		cp.Body = append([]byte(nil), resp.Body...)
		c.mu.Unlock()
		return &cp, true
	}
	c.log = append(c.log, Event{
		Seq: seq, Group: group, Query: query, Key: key, Hit: false,
		Reason: "键首次出现，缓存中无对应条目（MISS-COLD）",
	})
	c.mu.Unlock()

	resp := fn()
	c.mu.Lock()
	c.store[key] = resp
	c.mu.Unlock()
	return resp, false
}

// Log 返回逐条日志副本。
func (c *Cache) Log() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Event, len(c.log))
	copy(out, c.log)
	return out
}

// Stats 返回按组聚合的访问数、命中数与命中率。
func (c *Cache) Stats() map[string][3]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := map[string][3]int{}
	for _, e := range c.log {
		s := m[e.Group]
		s[0]++
		if e.Hit {
			s[1]++
		}
		m[e.Group] = s
	}
	return m
}

// PrintLog 输出逐条日志，供人工核对。
func (c *Cache) PrintLog(prefix string) {
	for _, e := range c.Log() {
		mark := "HIT "
		reason := ""
		if !e.Hit {
			mark = "MISS"
			reason = " " + e.Reason
		}
		fmt.Printf("%s #%02d [%s] %s query=%q key=%q%s\n", prefix, e.Seq, e.Group, mark, e.Query, e.Key, reason)
	}
}
