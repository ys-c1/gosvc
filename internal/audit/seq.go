// 实体内部单调序号器。
//
// 序号只在单个实体（EntityType+EntityID）内单调递增：不同实体各自一把锁，
// 不会互相阻塞。若改成全局一把锁，热点实体的高并发写入会把全库写入串行化，
// 吞吐直接腰斩——而跨实体的先后关系本就没有审计语义，全局单调只付代价、不收收益。
package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gosvc/internal/model"
)

// maxSeqTries 限制同一实体抢序号的 CAS 冲突重试次数。
const maxSeqTries = 10

// SeqStore 持久化每个实体的高水位序号。
// 实现必须能在进程重启后读出旧水位，不能每次启动从 0 重编。
type SeqStore interface {
	// Load 取实体当前高水位；实体首次出现时返回 (0, nil)，表示下一个号是 1。
	Load(entityType, entityID string) (int64, error)
	// CAS 仅当存储值==want 时推进到 next，否则返回 ErrSeqConflict 让调用方重试。
	CAS(entityType, entityID string, want, next int64) error
	// Bootstrap 用已有审计数据的最大序号回填水位（迁移/冷启动场景）。
	Bootstrap(high map[string]int64) error
}

// ErrSeqConflict 表示 CAS 期间水位被别的写入者推进，调用方应重新 Load 再试。
var ErrSeqConflict = errors.New("序号水位冲突，请重试")

// key 拼实体域键，与 Record.EntityKey 保持一致。
func key(entityType, entityID string) string {
	return entityType + "\x00" + entityID
}

// MemSeqStore 是内存版高水位表，供测试与单进程演示使用；重启即失，
// 生产应换 FileSeqStore 或数据库表。
type MemSeqStore struct {
	mu sync.Mutex
	m  map[string]int64
}

// NewMemSeqStore 建内存水位表。
func NewMemSeqStore() *MemSeqStore {
	return &MemSeqStore{m: map[string]int64{}}
}

// Load 实现 SeqStore。
func (s *MemSeqStore) Load(entityType, entityID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key(entityType, entityID)], nil
}

// CAS 实现 SeqStore。
func (s *MemSeqStore) CAS(entityType, entityID string, want, next int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(entityType, entityID)
	if s.m[k] != want {
		return ErrSeqConflict
	}
	s.m[k] = next
	return nil
}

// Bootstrap 实现 SeqStore：只增不减，避免旧水位被较小值覆盖。
func (s *MemSeqStore) Bootstrap(high map[string]int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range high {
		if v > s.m[k] {
			s.m[k] = v
		}
	}
	return nil
}

// Sequencer 按实体发号：每实体独立串行，实体间完全并行。
type Sequencer struct {
	store SeqStore

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex
}

// NewSequencer 建序号器，store 决定水位能否跨重启延续。
func NewSequencer(store SeqStore) (*Sequencer, error) {
	if store == nil {
		return nil, model.ErrBadRequest
	}
	return &Sequencer{store: store, locks: map[string]*sync.Mutex{}}, nil
}

func (s *Sequencer) lockFor(k string) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	mu, ok := s.locks[k]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[k] = mu
	}
	return mu
}

// Next 为一个实体领取下一个序号。同实体调用在本进程内串行化；
// 多进程/多副本写同一实体时，靠 store 的 CAS 兜底，冲突则重读重试。
func (s *Sequencer) Next(entityType, entityID string) (int64, error) {
	if entityType == "" || entityID == "" {
		return 0, model.ErrBadRequest
	}
	k := key(entityType, entityID)
	mu := s.lockFor(k)
	mu.Lock()
	defer mu.Unlock()

	for i := 0; i < maxSeqTries; i++ {
		cur, err := s.store.Load(entityType, entityID)
		if err != nil {
			return 0, err
		}
		next := cur + 1
		if err := s.store.CAS(entityType, entityID, cur, next); err != nil {
			if errors.Is(err, ErrSeqConflict) {
				continue // 别的副本推进了水位，重读再抢
			}
			return 0, err
		}
		return next, nil
	}
	return 0, fmt.Errorf("实体 %s 抢序号重试 %d 次仍冲突", k, maxSeqTries)
}

// fileEntry 是水位文件的一行 JSON。
type fileEntry struct {
	EntityType string `json:"entity_type"`
	EntityID   string `json:"entity_id"`
	High       int64  `json:"high"`
}

// FileSeqStore 把高水位落盘：每次推进后整表原子重写（写临时文件 + rename），
// 进程重启读回同一文件，序号继续递增而不是从 0 开始。
// 适合中低写入量的单节点；高写入量应换成数据库序列表（同一套接口）。
type FileSeqStore struct {
	path string
	mu   sync.Mutex
	m    map[string]int64
}

// OpenFileSeqStore 打开或创建水位文件；文件存在则载入旧水位。
func OpenFileSeqStore(path string) (*FileSeqStore, error) {
	if path == "" {
		return nil, model.ErrBadRequest
	}
	s := &FileSeqStore{path: path, m: map[string]int64{}}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var e fileEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("水位文件 %s 损坏: %w", path, err)
		}
		s.m[key(e.EntityType, e.EntityID)] = e.High
	}
	return s, sc.Err()
}

// Load 实现 SeqStore。
func (s *FileSeqStore) Load(entityType, entityID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key(entityType, entityID)], nil
}

// CAS 实现 SeqStore：先内存比对，推进成功后立刻原子落盘；
// 落盘失败回滚内存值，保证内存与文件一致。
func (s *FileSeqStore) CAS(entityType, entityID string, want, next int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(entityType, entityID)
	if s.m[k] != want {
		return ErrSeqConflict
	}
	prev := s.m[k]
	s.m[k] = next
	if err := s.flushLocked(); err != nil {
		s.m[k] = prev
		return err
	}
	return nil
}

// Bootstrap 实现 SeqStore：用历史审计的最大序号回填，并落盘。
func (s *FileSeqStore) Bootstrap(high map[string]int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for k, v := range high {
		if v > s.m[k] {
			s.m[k] = v
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.flushLocked()
}

// flushLocked 整表写临时文件再 rename，保证水位文件要么是旧表、要么是新表。
func (s *FileSeqStore) flushLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".seq-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // rename 成功后 Remove 对不存在的文件无副作用

	bw := bufio.NewWriter(tmp)
	enc := json.NewEncoder(bw)
	for k, high := range s.m {
		et, eid := splitKey(k)
		if err := enc.Encode(fileEntry{EntityType: et, EntityID: eid, High: high}); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// splitKey 拆 EntityKey 拼出来的键。
func splitKey(k string) (entityType, entityID string) {
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			return k[:i], k[i+1:]
		}
	}
	return k, ""
}
