package canary

import (
	"fmt"
	"math"
	"sort"
)

// ProfileUser 是带画像的用户，用于分层对齐分配。
type ProfileUser struct {
	UID    string
	Tier   string // 如 free / pro / ent
	Region string // 如 east / south / north / west
}

// AlignedAssign 在 tier×region 画像层内按目标权重 p 分配新版配额，
// 再用层内稳定 FNV 排序选取具体用户。分配只依赖 uid、画像与权重组 ID，
// 因此同一用户的多次刷新归属恒定（粘性不被对齐破坏），
// 同时每个画像层的新版占比被拉到目标权重附近。
//
// 配额用最大余数法：每层基础配额 floor(p*n_s)，剩余席位按小数部分降序补发，
// 全局新版人数精确等于 round(p*len(users))。
//
// 该函数与 artifacts/canary_sim/simulate.py 的 aligned_assign 同算法、同排序键
// （Salt|align|<wgID>|uid|<uid> 的 FNV-1a32 升序，uid 兜底）。
func AlignedAssign(users []ProfileUser, p float64, wgID string) map[string]Version {
	strata := map[string][]ProfileUser{}
	var order []string
	for _, u := range users {
		key := u.Tier + "|" + u.Region
		if _, ok := strata[key]; !ok {
			order = append(order, key)
		}
		strata[key] = append(strata[key], u)
	}

	totalQuota := int(math.Round(p * float64(len(users))))
	rawQuota := make(map[string]float64, len(order))
	quota := make(map[string]int, len(order))
	sumFloor := 0
	for _, key := range order {
		q := p * float64(len(strata[key]))
		rawQuota[key] = q
		quota[key] = int(math.Floor(q))
		sumFloor += quota[key]
	}

	// 剩余席位按配额小数部分降序、层键升序分配，保证确定性。
	candidates := append([]string(nil), order...)
	sort.Slice(candidates, func(i, j int) bool {
		fi := rawQuota[candidates[i]] - math.Floor(rawQuota[candidates[i]])
		fj := rawQuota[candidates[j]] - math.Floor(rawQuota[candidates[j]])
		if fi != fj {
			return fi > fj
		}
		return candidates[i] < candidates[j]
	})
	remainder := totalQuota - sumFloor
	for i := 0; i < remainder && i < len(candidates); i++ {
		quota[candidates[i]]++
	}

	assignment := make(map[string]Version, len(users))
	for _, key := range order {
		members := append([]ProfileUser(nil), strata[key]...)
		sort.Slice(members, func(i, j int) bool {
			hi := FNV32(fmt.Sprintf("%s|align|%s|uid|%s", Salt, wgID, members[i].UID))
			hj := FNV32(fmt.Sprintf("%s|align|%s|uid|%s", Salt, wgID, members[j].UID))
			if hi != hj {
				return hi < hj
			}
			return members[i].UID < members[j].UID
		})
		for i, u := range members {
			if i < quota[key] {
				assignment[u.UID] = New
			} else {
				assignment[u.UID] = Old
			}
		}
	}
	return assignment
}
