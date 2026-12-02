package dedup

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// randomName 生成 128 bit 随机十六进制对象名（UUIDv4 风格的不可预测名）。
// 随机源失败时直接 panic：这是宿主环境基本能力，失败意味着系统已不可信。
func randomName() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Errorf("dedup: 读取随机源失败: %w", err))
	}
	return hex.EncodeToString(b)
}

// RandomNameStore 模拟题面现状的上传落盘策略：
// 接口按随机名落盘，每次请求生成全新对象名，全程不做"内容是否已存在"的查找。
// 因此同一逻辑文件被投递 N 次，清单里就有 N 个对象，其中 N-1 个是冗余副本。
type RandomNameStore struct {
	objects []Object
}

// NewRandomNameStore 建一个空的随机名存储（清单即内存切片）。
func NewRandomNameStore() *RandomNameStore {
	return &RandomNameStore{}
}

// Put 处理一次投递：永远生成新随机名并登记一个新对象，Stored 恒为 true。
func (s *RandomNameStore) Put(group, tenantID string, attempt int, data []byte) PutResult {
	cid := ContentID(data)
	key := Key{TenantID: tenantID, ContentID: cid}
	obj := Object{
		Group:     group,
		TenantID:  tenantID,
		DedupKey:  key.String(),
		ObjectKey: fmt.Sprintf("uploads/%s/%s.bin", tenantID, randomName()),
		SizeBytes: int64(len(data)),
		ContentID: cid,
		Attempt:   attempt,
		Strategy:  "random-uuid",
	}
	s.objects = append(s.objects, obj)
	return PutResult{Object: obj, Stored: true}
}

// Objects 返回清单快照（副本，调用方修改不影响存储）。
func (s *RandomNameStore) Objects() []Object {
	out := make([]Object, len(s.objects))
	copy(out, s.objects)
	return out
}

// CASStore 是内容摘要命名（content-addressed storage）策略：
// 对象路径就是去重键 <tenant>/<content_id>。写入前先查键，命中则复用既有对象。
type CASStore struct {
	byKey    map[string]Object
	order    []string // 规范对象的插入顺序，保证清单稳定
	attempts int      // 累计投递次数（含命中）
}

// NewCASStore 建一个空的 CAS 存储。
func NewCASStore() *CASStore {
	return &CASStore{byKey: map[string]Object{}}
}

// Put 处理一次投递：先算全量摘要得到键，键已存在则记一次去重命中、不落盘。
func (s *CASStore) Put(group, tenantID string, attempt int, data []byte) PutResult {
	s.attempts++
	cid := ContentID(data)
	key, err := NewKey(tenantID, cid)
	if err != nil {
		// ContentID 由本包生成，形态必然合法；防御性处理。
		panic(err)
	}
	ks := key.String()
	if existing, ok := s.byKey[ks]; ok {
		return PutResult{Object: existing, Stored: false, DedupHit: true}
	}
	obj := Object{
		Group:     group,
		TenantID:  tenantID,
		DedupKey:  ks,
		ObjectKey: fmt.Sprintf("cas/%s/%s.bin", tenantID, cid),
		SizeBytes: int64(len(data)),
		ContentID: cid,
		Attempt:   attempt, // 规范对象由该组第一次投递创建
		Strategy:  "cas-keyed",
	}
	s.byKey[ks] = obj
	s.order = append(s.order, ks)
	return PutResult{Object: obj, Stored: true}
}

// Objects 返回规范对象清单（每个去重键恰一条）。
func (s *CASStore) Objects() []Object {
	out := make([]Object, 0, len(s.order))
	for _, ks := range s.order {
		out = append(out, s.byKey[ks])
	}
	return out
}

// Attempts 返回累计投递次数。
func (s *CASStore) Attempts() int { return s.attempts }

// Hits 返回去重命中次数（= 总投递次数 - 规范对象数）。
func (s *CASStore) Hits() int { return s.attempts - len(s.order) }
