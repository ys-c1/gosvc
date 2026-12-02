// Package dedup 实现文件上传的内容去重键，以及两种落盘命名策略的参考机制。
//
// 它把题面的两条路径固化为可测试的代码事实：
//
//   - RandomNameStore：上传接口按随机名落盘，不做内容查找，同一文件的每次
//     投递都产生一个新对象（重传 N 次 => N 个对象、N-1 个冗余副本）。
//   - CASStore：按去重键 Key{TenantID, ContentID} 命名（内容寻址存储），
//     同键对象已存在时不再落盘（重传 N 次 => 1 个对象、N-1 次命中）。
//
// 本包只保存对象元数据与内容标识，不保留文件字节；百兆级实物实验由
// artifacts/scripts/dedup_experiment.py 在真实文件系统上完成。
package dedup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// ContentID 是文件完整字节的内容标识："sha256:" 前缀 + 64 位小写十六进制摘要。
// 它只由文件字节决定，与原始文件名、上传时间、随机对象名均无关。
func ContentID(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Key 是文件去重键的字段集合——恰好两个维度：
//
//   - TenantID  ：租户维度，构成隔离 / 鉴权 / 配额 / 计费边界；
//   - ContentID ：内容标识，文件全量字节的 SHA-256（带算法前缀，防算法升级歧义）。
//
// 即：去重键集合 = 内容标识 + 租户维度，不多字段也不少字段。
// 同名文件、同大小文件、同客户端会话都不进入键；不同租户即使内容完全相同，
// 键也不同（是否在物理层共享 blob 是存储布局问题，见 report 第 4 节）。
type Key struct {
	TenantID  string `json:"tenant_id"`
	ContentID string `json:"content_id"`
}

// NewKey 构造去重键并校验两个字段的基本形态。
func NewKey(tenantID, contentID string) (Key, error) {
	if strings.TrimSpace(tenantID) == "" {
		return Key{}, fmt.Errorf("dedup: tenant_id 为空")
	}
	const prefix = "sha256:"
	if !strings.HasPrefix(contentID, prefix) || len(contentID) != len(prefix)+hex.EncodedLen(sha256.Size) {
		return Key{}, fmt.Errorf("dedup: content_id 必须形如 sha256:<64 hex>，得到 %q", contentID)
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(contentID, prefix)); err != nil {
		return Key{}, fmt.Errorf("dedup: content_id 摘要不是合法 hex: %w", err)
	}
	return Key{TenantID: tenantID, ContentID: contentID}, nil
}

// String 返回规范键字符串：<tenant_id>|<content_id>。
// 竖线不在租户 id 与 content_id 的字符集内，因此无转义歧义。
func (k Key) String() string {
	return k.TenantID + "|" + k.ContentID
}

// Object 是存储清单中的一条对象记录（元数据）。
type Object struct {
	Group     string `json:"group"`      // 实验组标签，如 G_N5 / P_TENANT
	TenantID  string `json:"tenant_id"`  // 租户维度
	DedupKey  string `json:"dedup_key"`  // Key.String()
	ObjectKey string `json:"object_key"` // 桶内对象名（随机名路径或 CAS 键路径）
	SizeBytes int64  `json:"size_bytes"` // 文件字节数
	ContentID string `json:"content_id"` // 内容标识
	Attempt   int    `json:"attempt_no"` // 该组内第几次投递（1 = 首次）
	Strategy  string `json:"strategy"`   // random-uuid | cas-keyed
}

// PutResult 描述一次投递的落盘结果。
type PutResult struct {
	Object   Object `json:"object"`
	Stored   bool   `json:"stored"`    // 本次是否真正写入了一个新对象
	DedupHit bool   `json:"dedup_hit"` // 是否命中已有去重键
}
