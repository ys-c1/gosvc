package cachekey_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gosvc/internal/cachekey"
)

// TestOrderKeyTwoTenantsSameOrderNo 复现题设 N=2 示例：两个租户用同一个
// 订单号，修复后的键必须不同；而事故故障键确实相同（根因对照）。
func TestOrderKeyTwoTenantsSameOrderNo(t *testing.T) {
	const orderNo = "ORD-000001"

	acme, err := cachekey.OrderKey("acme", orderNo)
	if err != nil {
		t.Fatalf("OrderKey(acme) 返回错误: %v", err)
	}
	beta, err := cachekey.OrderKey("beta", orderNo)
	if err != nil {
		t.Fatalf("OrderKey(beta) 返回错误: %v", err)
	}

	if acme == beta {
		t.Fatalf("跨租户同订单号产生相同缓存键（串号根因未消除）: %q", acme)
	}
	wantAcme := "order|tenant_id=acme|order_no=ORD-000001"
	if acme != wantAcme {
		t.Fatalf("键格式不符合规范:\n got %q\nwant %q", acme, wantAcme)
	}
	if !strings.Contains(acme, "tenant_id=acme") || !strings.Contains(beta, "tenant_id=beta") {
		t.Fatalf("租户维度未显式进入键: %q / %q", acme, beta)
	}

	// 故障键对照：两个租户映射到同一个键，这正是客户看到别人数据的原因。
	if got := cachekey.BrokenOrderKey(orderNo); got != "order:ORD-000001" {
		t.Fatalf("故障键格式异常: %q", got)
	}
	if cachekey.BrokenOrderKey(orderNo) == cachekey.BrokenOrderKey(orderNo) {
		t.Log("对照确认：BrokenOrderKey 对任意租户都返回同一键 -> 缺少租户维度")
	}
}

// TestCrossTenantSameOrderNoNeverCollides 对应题设 N=200 示例：
// 200 个租户共用同一订单号时，200 个键必须两两不同。
func TestCrossTenantSameOrderNoNeverCollides(t *testing.T) {
	seen := make(map[string]string, 200)
	for i := 1; i <= 200; i++ {
		tenant := fmt.Sprintf("t%03d", i)
		key, err := cachekey.OrderKey(tenant, "ORD-000001")
		if err != nil {
			t.Fatalf("N=%d OrderKey 错误: %v", i, err)
		}
		if prev, ok := seen[key]; ok {
			t.Fatalf("键碰撞: tenant=%s 与 %s 共用键 %q", tenant, prev, key)
		}
		seen[key] = tenant
	}
	if len(seen) != 200 {
		t.Fatalf("去重后键数 = %d, want 200", len(seen))
	}
}

// TestOrderKeyStable 同输入必须生成稳定键（缓存键要求确定性）。
func TestOrderKeyStable(t *testing.T) {
	k1, _ := cachekey.OrderKey("acme", "ORD-123456")
	k2, _ := cachekey.OrderKey("acme", "ORD-123456")
	if k1 != k2 {
		t.Fatalf("同输入键不稳定: %q vs %q", k1, k2)
	}
}

// TestOrderKeyRejectsInvalidComponents 空值与分隔符/控制字符必须被拒绝，
// 防止键拼接歧义造成的隐性碰撞。
func TestOrderKeyRejectsInvalidComponents(t *testing.T) {
	cases := []struct {
		tenant  string
		orderNo string
		wantErr error
	}{
		{"", "ORD-1", cachekey.ErrEmptyTenantID},
		{"   ", "ORD-1", cachekey.ErrEmptyTenantID},
		{"acme", "", cachekey.ErrEmptyOrderNo},
		{"acme", "  ", cachekey.ErrEmptyOrderNo},
		{"a|order_no=X", "ORD-1", cachekey.ErrBadComponent}, // 分隔符注入
		{"a=b", "ORD-1", cachekey.ErrBadComponent},
		{"acme\n", "ORD-1", cachekey.ErrBadComponent},        // 控制字符
		{"acme", "ORD\t1", cachekey.ErrBadComponent},
	}
	for _, tc := range cases {
		if _, err := cachekey.OrderKey(tc.tenant, tc.orderNo); !errors.Is(err, tc.wantErr) {
			t.Errorf("OrderKey(%q,%q) err = %v, want %v", tc.tenant, tc.orderNo, err, tc.wantErr)
		}
	}
}

// TestIsolationDimensionsSet 固化设计结论：键必须包含的维度集合
// 等于隔离维度集合，当前基数为 1（tenant_id）。
func TestIsolationDimensionsSet(t *testing.T) {
	if len(cachekey.IsolationDimensions) != 1 {
		t.Fatalf("隔离维度集合基数 = %d, want 1; 实际 %v", len(cachekey.IsolationDimensions), cachekey.IsolationDimensions)
	}
	if cachekey.IsolationDimensions[0] != "tenant_id" {
		t.Fatalf("唯一隔离维度应为 tenant_id, got %q", cachekey.IsolationDimensions[0])
	}
}

func TestMustOrderKeyPanicsOnInvalid(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("MustOrderKey 对非法输入应当 panic")
		}
	}()
	_ = cachekey.MustOrderKey("", "ORD-1")
}
