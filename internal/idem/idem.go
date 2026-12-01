// Package idem 提供幂等键存储：同键只执行一次，命中复用首次响应。
package idem

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"gosvc/internal/model"
)

// DeriveKey 把调用方给的裸键与所有影响结果的请求字段拼成实际存储键。
//
// 字段集合刻意不做白名单：请求体的任何一个字节不同都算不同请求。
// 归一化只做 JSON 的键序与空白，不丢弃任何字段，也不区分「是否影响结果」——
// 调用方无法靠自觉，服务端也不去猜。
//
// tenant 必须由调用方在进入鉴权中间件前解析好传入：Req.Tenant 是鉴权中间件
// 回填的，派生键时还拿不到。
func DeriveKey(callerKey, tenant string, req *model.Req) string {
	sum := sha256.Sum256(canonicalBody(req.Body))
	h := sha256.New()
	for _, part := range []string{
		callerKey,
		tenant,
		req.Method,
		normalizePath(req.Path),
		hex.EncodeToString(sum[:]),
	} {
		h.Write([]byte(strconv.Itoa(len(part))))
		h.Write([]byte{':'})
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalBody 对合法 JSON 做键排序；非法 JSON 原样返回，仍参与摘要。
func canonicalBody(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return b
	}
	out, err := json.Marshal(v)
	if err != nil {
		return b
	}
	return out
}

// normalizePath 去掉首尾斜杠，避免 "/a/b" 与 "/a/b/" 被当成不同路径。
func normalizePath(p string) string {
	for len(p) > 0 && p[0] == '/' {
		p = p[1:]
	}
	for len(p) > 0 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return p
}

type entry struct {
	resp *model.Resp
	at   time.Time
}

// Store 是带 TTL 的幂等表。
type Store struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]entry
}

// New 建表。
func New(ttl time.Duration) *Store {
	return &Store{ttl: ttl, m: map[string]entry{}}
}

// Len 返回当前有效条目数。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc()
	return len(s.m)
}

func (s *Store) gc() {
	now := time.Now()
	for k, v := range s.m {
		if now.Sub(v.at) > s.ttl {
			delete(s.m, k)
		}
	}
}

// Do 同键只执行一次。第二个返回值表示是否命中缓存。
func (s *Store) Do(key string, fn func() *model.Resp) (*model.Resp, bool) {
	s.mu.Lock()
	s.gc()
	if e, ok := s.m[key]; ok {
		s.mu.Unlock()
		cp := *e.resp
		cp.Body = append([]byte(nil), e.resp.Body...)
		return &cp, true
	}
	s.mu.Unlock()

	resp := fn()
	if resp == nil {
		return &model.Resp{Code: 500}, false
	}
	s.mu.Lock()
	s.m[key] = entry{resp: resp, at: time.Now()}
	s.mu.Unlock()
	return resp, false
}
