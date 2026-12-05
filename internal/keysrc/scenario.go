package keysrc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"time"
)

// Scenario 是四组点击间隔的确定性场景规格（对应 analysis/data/click-scenario.json）。
// 题面参数：示例间隔 200ms 与 5s；每组客户数 1000。
type Scenario struct {
	ScenarioID           string      `json:"scenario_id"`
	Title                string      `json:"title"`
	Seed                 int64       `json:"seed"`
	Tenant               string      `json:"tenant"`
	Token                string      `json:"token"`
	IDemTTLSeconds       int         `json:"idem_ttl_seconds"`
	BaseTimeUTC          string      `json:"base_time_utc"`
	TimestampPrecisionMS int64       `json:"timestamp_precision_ms"`
	CoarsePrecisionMS    int64       `json:"coarse_precision_ms"`
	CustomersPerGroup    int         `json:"customers_per_group"`
	AnchorIntervalsMS    []int64     `json:"anchor_interval_ms"`
	Groups               []GroupSpec `json:"groups"`
}

// GroupSpec 是一组点击间隔画像。
type GroupSpec struct {
	ID       string       `json:"id"`
	Code     string       `json:"code"`
	Label    string       `json:"label"`
	N        int          `json:"customers"`
	Anchor   bool         `json:"anchor,omitempty"`
	Interval IntervalSpec `json:"interval"`
}

// Pair 是一个客户的一次“连点两次”会话：两次点击的时刻、间隔与四个业务标识。
// 两次点击携带的订单提交体完全相同（Payload）。
type Pair struct {
	Group       string          `json:"group_id"`
	GroupCode   string          `json:"group_code"`
	Customer    string          `json:"customer_id"`
	Index       int             `json:"index"` // 组内 0-based
	T1MS        int64           `json:"t1_ms"`
	DeltaMS     int64           `json:"delta_ms"`
	T2MS        int64           `json:"t2_ms"`
	PhaseMS     int64           `json:"phase_ms"` // T1 在秒桶内的相位（粗粒度实验用）
	OrderNo     string          `json:"order_no"`
	SubmitToken string          `json:"submit_token"`
	CartID      string          `json:"cart_id"`
	ContentHash string          `json:"content_hash"`
	Payload     OrderSubmission `json:"payload"`
}

// LoadScenario 从 JSON 文件读场景规格。
func LoadScenario(path string) (*Scenario, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Scenario
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("解析场景 %s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// Validate 检查题面参数与组定义完整。
func (s *Scenario) Validate() error {
	if len(s.Groups) != 4 {
		return fmt.Errorf("四组点击间隔，实际 %d 组", len(s.Groups))
	}
	if s.CustomersPerGroup != 1000 {
		return fmt.Errorf("每组客户数应为题面参数 1000，实际 %d", s.CustomersPerGroup)
	}
	if len(s.AnchorIntervalsMS) != 2 || s.AnchorIntervalsMS[0] != 200 || s.AnchorIntervalsMS[1] != 5000 {
		return fmt.Errorf("题面示例间隔应为 [200,5000]ms，实际 %v", s.AnchorIntervalsMS)
	}
	if s.TimestampPrecisionMS != 1 || s.CoarsePrecisionMS != 1000 {
		return fmt.Errorf("精度参数应为毫秒键 1ms / 秒键 1000ms")
	}
	for _, g := range s.Groups {
		if g.N != 1000 {
			return fmt.Errorf("组 %s 客户数应为 1000，实际 %d", g.ID, g.N)
		}
	}
	return nil
}

// BaseMS 返回场景基准时刻的毫秒 epoch（秒对齐）。
func (s *Scenario) BaseMS() int64 {
	t, err := time.Parse(time.RFC3339, s.BaseTimeUTC)
	if err != nil {
		panic(err)
	}
	return t.UnixMilli()
}

// GroupByID 按 ID 找组。
func (s *Scenario) GroupByID(id string) (GroupSpec, bool) {
	for _, g := range s.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return GroupSpec{}, false
}

// SKU 目录（确定性，不依赖网络）。
var skuCatalog = []struct {
	SKU   string
	Price int64
	Specs []string
}{
	{"SKU-TEA-001", 12800, []string{"500g/罐装", "1kg/袋装"}},
	{"SKU-CUP-002", 3900, []string{"350ml/白", "500ml/黑"}},
	{"SKU-BOOK-003", 5950, []string{"平装", "精装"}},
	{"SKU-SNACK-004", 2580, []string{"原味", "辣味"}},
	{"SKU-PEN-005", 1500, []string{"0.5mm/黑", "0.7mm/蓝"}},
}

var couponCatalog = []string{"", "COUPON-9", "COUPON-NEW", ""}

// GeneratePairs 按场景规格确定性展开全部会话（固定种子，重复运行逐字节一致）。
//
// 时间戳布局：每个客户占一个 10s 槽位（T1 = base + i*10000 + phase），
// 而所有间隔 Δ ≤ 8000ms，保证同一运行内全部点击时间戳互不相同、
// 各会话时间窗不重叠 —— 这样毫秒时间戳键在共享幂等表中也不会跨客户碰撞，
// 对账可以严格按“每对连点”归因；秒级粗键的逐对实验则用独立 Store 评估。
func (s *Scenario) GeneratePairs() []Pair {
	base := s.BaseMS()
	var out []Pair
	for gi, g := range s.Groups {
		n := g.N
		if n <= 0 {
			n = s.CustomersPerGroup
		}
		deltaRng := rand.New(rand.NewSource(s.Seed + int64(gi)*100003))
		phaseRng := rand.New(rand.NewSource(s.Seed + 777 + int64(gi)*100003))
		payloadRng := rand.New(rand.NewSource(s.Seed + 4242 + int64(gi)*100003))
		for i := 0; i < n; i++ {
			delta := sampleInterval(g.Interval, deltaRng)
			phase := phaseRng.Int63n(s.CoarsePrecisionMS) // 0..999，桶内相位
			t1 := base + int64(i)*10000 + phase
			t2 := t1 + delta
			cust := CustomerID(g.Code, i)
			payload := buildPayload(g.Code, i, cust, payloadRng)
			tokenHash := sha256.Sum256([]byte(fmt.Sprintf("submit-token|%d|%s|%d", s.Seed, g.ID, i)))
			token := fmt.Sprintf("%x-%x-%x-%x-%x", tokenHash[0:4], tokenHash[4:6], tokenHash[6:8], tokenHash[8:10], tokenHash[10:16])
			out = append(out, Pair{
				Group:       g.ID,
				GroupCode:   g.Code,
				Customer:    cust,
				Index:       i,
				T1MS:        t1,
				DeltaMS:     delta,
				T2MS:        t2,
				PhaseMS:     phase,
				OrderNo:     FormatOrderNo(g.Code, i),
				SubmitToken: token,
				CartID:      fmt.Sprintf("CART-%s-%04d", g.Code, i+1),
				ContentHash: MustContentFingerprint(payload),
				Payload:     payload,
			})
		}
	}
	return out
}

// PairsOfGroup 过滤出某一组的对（保持生成顺序）。
func PairsOfGroup(all []Pair, groupID string) []Pair {
	var out []Pair
	for _, p := range all {
		if p.Group == groupID {
			out = append(out, p)
		}
	}
	return out
}

// PayloadBytes 返回提交体的 JSON 字节（两次点击复用同一字节切片）。
func (p Pair) PayloadBytes() []byte {
	b, err := json.Marshal(p.Payload)
	if err != nil {
		panic(err)
	}
	return b
}

func sampleInterval(spec IntervalSpec, r *rand.Rand) int64 {
	switch spec.Kind {
	case "fixed":
		return spec.DeltaMS
	case "uniform":
		if spec.MaxMS <= spec.MinMS {
			return spec.MinMS
		}
		return spec.MinMS + r.Int63n(spec.MaxMS-spec.MinMS+1)
	case "mixture":
		var total float64
		for _, c := range spec.Components {
			total += c.Weight
		}
		u := r.Float64() * total
		acc := 0.0
		for _, c := range spec.Components {
			acc += c.Weight
			if u <= acc {
				return sampleInterval(c.IntervalSpec, r)
			}
		}
		return spec.Components[len(spec.Components)-1].DeltaMS
	default:
		return 0
	}
}

func buildPayload(groupCode string, i int, customer string, r *rand.Rand) OrderSubmission {
	nLines := 1 + r.Intn(3) // 1..3 行
	lines := make([]OrderLine, 0, nLines)
	used := map[string]bool{}
	for len(lines) < nLines {
		sku := skuCatalog[r.Intn(len(skuCatalog))]
		if used[sku.SKU] {
			continue
		}
		used[sku.SKU] = true
		spec := sku.Specs[r.Intn(len(sku.Specs))]
		lines = append(lines, OrderLine{
			SKU:      sku.SKU,
			Qty:      1 + r.Intn(3),
			PriceFen: sku.Price,
			Spec:     spec,
		})
	}
	coupon := couponCatalog[(i+len(groupCode))%len(couponCatalog)]
	return OrderSubmission{
		CustomerID: customer,
		Lines:      lines,
		AddressID:  fmt.Sprintf("ADDR-%s-%04d", groupCode, i+1),
		Coupon:     coupon,
	}
}

// WritePairsJSONL 把成对会话写成 JSONL（每行一个 Pair）。
func WritePairsJSONL(path string, pairs []Pair) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, p := range pairs {
		if err := enc.Encode(p); err != nil {
			return err
		}
	}
	return w.Flush()
}

// ReadPairsJSONL 读回 JSONL 成对会话。
func ReadPairsJSONL(path string) ([]Pair, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Pair
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var p Pair
		if err := json.Unmarshal(line, &p); err != nil {
			return nil, fmt.Errorf("解析 %s: %w", path, err)
		}
		out = append(out, p)
	}
	return out, sc.Err()
}

// ShortHash 返回字符串的短 sha256（用于产物里的可读标识）。
func ShortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}
