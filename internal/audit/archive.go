package audit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ExportOptions 描述一次归档导出。
type ExportOptions struct {
	Policy   string // 策略版本名，写入清单便于审计追溯
	Operator string // 触发方（sweeper / 合规账号）
}

// Bundle 是一个归档导出包的清单。数据为 <BundleID>.jsonl，
// 清单为 <BundleID>.manifest.json，含条数与 SHA-256，可独立校验。
type Bundle struct {
	ID        string    `json:"bundle_id"`
	CreatedAt time.Time `json:"created_at"`
	Policy    string    `json:"policy"`
	Operator  string    `json:"operator,omitempty"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Kinds     []Kind    `json:"kinds"`
	Count     int       `json:"count"`
	DataFile  string    `json:"data_file"`
	SHA256    string    `json:"sha256"`
}

// Exporter 是归档导出能力的抽象；生产实现可以是本地目录、对象存储
// （带对象锁/WORM）或合规归档系统。测试可注入失败实现验证“导出失败不删除”。
type Exporter interface {
	Export(recs []Record, opts ExportOptions) (Bundle, error)
}

// Archive 是目录型归档导出器（参考实现）。
type Archive struct {
	dir string
	mu  sync.Mutex
}

// NewArchive 打开归档目录。
func NewArchive(dir string) (*Archive, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("audit: 创建归档目录 %s: %w", dir, err)
	}
	return &Archive{dir: dir}, nil
}

// Dir 返回归档目录。
func (a *Archive) Dir() string { return a.dir }

// Export 把一批记录写成一个归档包（JSONL + 清单 + 校验和）。
func (a *Archive) Export(recs []Record, opts ExportOptions) (Bundle, error) {
	if len(recs) == 0 {
		return Bundle{}, fmt.Errorf("audit: 空记录不能导出归档")
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	rs := make([]Record, len(recs))
	copy(rs, recs)
	sort.Slice(rs, func(i, j int) bool { return rs[i].Time.Before(rs[j].Time) })

	id := NewID()
	dataName := id + ".jsonl"
	dataPath := filepath.Join(a.dir, dataName)
	if err := writeJSONLAtomic(dataPath, rs); err != nil {
		return Bundle{}, err
	}
	sum, err := fileSHA256(dataPath)
	if err != nil {
		return Bundle{}, err
	}
	kinds := map[Kind]struct{}{}
	for _, r := range rs {
		kinds[r.Kind] = struct{}{}
	}
	kindList := make([]Kind, 0, len(kinds))
	for k := range kinds {
		kindList = append(kindList, k)
	}
	sort.Slice(kindList, func(i, j int) bool { return kindList[i] < kindList[j] })

	b := Bundle{
		ID:        id,
		CreatedAt: time.Now().UTC(),
		Policy:    opts.Policy,
		Operator:  opts.Operator,
		From:      rs[0].Time,
		To:        rs[len(rs)-1].Time,
		Kinds:     kindList,
		Count:     len(rs),
		DataFile:  dataName,
		SHA256:    sum,
	}
	mb, _ := json.MarshalIndent(b, "", "  ")
	if err := writeFileAtomic(filepath.Join(a.dir, id+".manifest.json"), mb, 0o640); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// Verify 重新计算归档包数据文件的 SHA-256 并核对条数，返回实际条数。
// 合规取证/恢复前应先 Verify。
func (a *Archive) Verify(bundleID string) (int, error) {
	mf := filepath.Join(a.dir, bundleID+".manifest.json")
	mb, err := os.ReadFile(mf)
	if err != nil {
		return 0, fmt.Errorf("audit: 读归档清单: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(mb, &b); err != nil {
		return 0, fmt.Errorf("audit: 解析归档清单: %w", err)
	}
	sum, err := fileSHA256(filepath.Join(a.dir, b.DataFile))
	if err != nil {
		return 0, err
	}
	if sum != b.SHA256 {
		return 0, fmt.Errorf("audit: 归档包 %s 校验和不一致：manifest=%s actual=%s", bundleID, b.SHA256, sum)
	}
	f, err := os.Open(filepath.Join(a.dir, b.DataFile))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	count := 0
	dec := json.NewDecoder(f)
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return 0, err
		}
		count++
	}
	if count != b.Count {
		return count, fmt.Errorf("audit: 归档包 %s 条数不一致：manifest=%d actual=%d", bundleID, b.Count, count)
	}
	return count, nil
}

// ListBundles 列出全部归档包清单（按创建时间排序）。
func (a *Archive) ListBundles() ([]Bundle, error) {
	entries, err := filepath.Glob(filepath.Join(a.dir, "*.manifest.json"))
	if err != nil {
		return nil, err
	}
	out := make([]Bundle, 0, len(entries))
	for _, mf := range entries {
		mb, err := os.ReadFile(mf)
		if err != nil {
			return nil, err
		}
		var b Bundle
		if err := json.Unmarshal(mb, &b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
