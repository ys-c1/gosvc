package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Segment 是一个冷存段的清单（manifest）。数据文件为同目录 <ID>.jsonl，
// 每行一条 Record；生产环境可把段目录换成对象存储桶（OSS/S3），
// 清单存入元数据库，查询时按 From/To/Kind 做段裁剪。
type Segment struct {
	ID     string    `json:"id"`
	File   string    `json:"file"`
	Kind   Kind      `json:"kind"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Count  int       `json:"count"`
	SHA256 string    `json:"sha256"`
}

// ColdStore 是段式冷存储，实现 Reader。
type ColdStore struct {
	dir string
	mu  sync.RWMutex
	seg []Segment
}

// NewColdStore 打开（必要时创建）冷存目录，并扫描已有清单重建段索引。
func NewColdStore(dir string) (*ColdStore, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("audit: 创建冷存目录 %s: %w", dir, err)
	}
	c := &ColdStore{dir: dir}
	entries, err := filepath.Glob(filepath.Join(dir, "*.manifest.json"))
	if err != nil {
		return nil, err
	}
	for _, mf := range entries {
		b, err := os.ReadFile(mf)
		if err != nil {
			return nil, fmt.Errorf("audit: 读冷段清单 %s: %w", mf, err)
		}
		var seg Segment
		if err := json.Unmarshal(b, &seg); err != nil {
			return nil, fmt.Errorf("audit: 解析冷段清单 %s: %w", mf, err)
		}
		c.seg = append(c.seg, seg)
	}
	sort.Slice(c.seg, func(i, j int) bool { return c.seg[i].From.Before(c.seg[j].From) })
	return c, nil
}

// Dir 返回冷存目录。
func (c *ColdStore) Dir() string { return c.dir }

// Segments 返回段清单快照。
func (c *ColdStore) Segments() []Segment {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Segment, len(c.seg))
	copy(out, c.seg)
	return out
}

// WriteSegment 把一批记录写成一个不可变段（记录会按时间排序），并落清单。
// 调用方应尽量按 Kind 分组，使段级 Kind 裁剪生效。
func (c *ColdStore) WriteSegment(recs []Record) (Segment, error) {
	if len(recs) == 0 {
		return Segment{}, fmt.Errorf("audit: 空批次不能写冷段")
	}
	rs := make([]Record, len(recs))
	copy(rs, recs)
	sort.Slice(rs, func(i, j int) bool { return rs[i].Time.Before(rs[j].Time) })

	id := NewID()
	dataName := id + ".jsonl"
	dataPath := filepath.Join(c.dir, dataName)
	if err := writeJSONLAtomic(dataPath, rs); err != nil {
		return Segment{}, err
	}
	sum, err := fileSHA256(dataPath)
	if err != nil {
		return Segment{}, err
	}
	seg := Segment{
		ID:     id,
		File:   dataName,
		Kind:   rs[0].Kind,
		From:   rs[0].Time,
		To:     rs[len(rs)-1].Time,
		Count:  len(rs),
		SHA256: sum,
	}
	// 批次内混类型时 Kind 置空，段裁剪退化为时间裁剪（仍正确）。
	for _, r := range rs[1:] {
		if r.Kind != seg.Kind {
			seg.Kind = ""
			break
		}
	}
	mfPath := filepath.Join(c.dir, id+".manifest.json")
	mb, _ := json.MarshalIndent(seg, "", "  ")
	if err := writeFileAtomic(mfPath, mb, 0o640); err != nil {
		return Segment{}, err
	}

	c.mu.Lock()
	c.seg = append(c.seg, seg)
	c.mu.Unlock()
	return seg, nil
}

// QueryAudit 实现 Reader：先用清单做时间/类型段裁剪，再逐段流式过滤。
func (c *ColdStore) QueryAudit(_ context.Context, q Query) ([]Record, error) {
	c.mu.RLock()
	segs := make([]Segment, len(c.seg))
	copy(segs, c.seg)
	c.mu.RUnlock()

	out := make([]Record, 0)
	for _, seg := range segs {
		if !q.From.IsZero() && seg.To.Before(q.From) {
			continue
		}
		if !q.To.IsZero() && seg.From.After(q.To) {
			continue
		}
		if len(q.Kinds) > 0 && seg.Kind != "" && !kindIn(q.Kinds, seg.Kind) {
			continue
		}
		rs, err := c.readSegment(seg)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if matchRecord(r, q) {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// All 读出冷存中的全部记录（清扫任务按记录级策略判定时使用）。
func (c *ColdStore) All() ([]Record, error) {
	c.mu.RLock()
	segs := make([]Segment, len(c.seg))
	copy(segs, c.seg)
	c.mu.RUnlock()
	var out []Record
	for _, seg := range segs {
		rs, err := c.readSegment(seg)
		if err != nil {
			return nil, err
		}
		out = append(out, rs...)
	}
	return out, nil
}

// UpdateRecords 对全部段做一次重写：drop 中的 ID 被删除，mark 中的
// ID 被打上导出包标记。受影响的段原子替换并刷新校验和与清单；
// 整段记录被删空时删除段文件并从索引移除。返回删除的记录数。
func (c *ColdStore) UpdateRecords(drop map[string]struct{}, mark map[string]string) (int, error) {
	if len(drop) == 0 && len(mark) == 0 {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	next := make([]Segment, 0, len(c.seg))
	for _, seg := range c.seg {
		rs, err := c.readSegmentLocked(seg)
		if err != nil {
			return removed, err
		}
		changed := false
		kept := make([]Record, 0, len(rs))
		for _, r := range rs {
			if _, ok := drop[r.ID]; ok {
				removed++
				changed = true
				continue
			}
			if bid, ok := mark[r.ID]; ok && r.ExportedBundle != bid {
				r.ExportedBundle = bid
				changed = true
			}
			kept = append(kept, r)
		}
		if !changed {
			next = append(next, seg)
			continue
		}
		if len(kept) == 0 {
			// 整段清空：删除数据文件与清单，不加入新索引。
			if err := os.Remove(filepath.Join(c.dir, seg.File)); err != nil && !os.IsNotExist(err) {
				return removed, err
			}
			if err := os.Remove(filepath.Join(c.dir, seg.ID+".manifest.json")); err != nil && !os.IsNotExist(err) {
				return removed, err
			}
			continue
		}
		dataPath := filepath.Join(c.dir, seg.File)
		if err := writeJSONLAtomic(dataPath, kept); err != nil {
			return removed, err
		}
		sum, err := fileSHA256(dataPath)
		if err != nil {
			return removed, err
		}
		seg.Count = len(kept)
		seg.From = kept[0].Time
		seg.To = kept[len(kept)-1].Time
		seg.SHA256 = sum
		mb, _ := json.MarshalIndent(seg, "", "  ")
		if err := writeFileAtomic(filepath.Join(c.dir, seg.ID+".manifest.json"), mb, 0o640); err != nil {
			return removed, err
		}
		next = append(next, seg)
	}
	c.seg = next
	return removed, nil
}

func (c *ColdStore) readSegment(seg Segment) ([]Record, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.readSegmentLocked(seg)
}

// readSegmentLocked 调用方需持有 c.mu（读锁或写锁均可）。
func (c *ColdStore) readSegmentLocked(seg Segment) ([]Record, error) {
	f, err := os.Open(filepath.Join(c.dir, seg.File))
	if err != nil {
		return nil, fmt.Errorf("audit: 打开冷段 %s: %w", seg.File, err)
	}
	defer f.Close()
	var rs []Record
	dec := json.NewDecoder(f)
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("audit: 解析冷段 %s: %w", seg.File, err)
		}
		rs = append(rs, r)
	}
	return rs, nil
}

func kindIn(kinds []Kind, k Kind) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}

func fileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func writeJSONLAtomic(path string, rs []Record) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".jsonl-tmp-*")
	if err != nil {
		return fmt.Errorf("audit: 建临时段文件: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	enc := json.NewEncoder(f)
	for _, r := range rs {
		if err := enc.Encode(r); err != nil {
			f.Close()
			return fmt.Errorf("audit: 写段记录: %w", err)
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeFileAtomic(path string, b []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".manifest-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
