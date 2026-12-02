package mask

import (
	"strings"
	"testing"
)

const testBody = `{"id_card":"11010119900307777X","phone":"13800138000","name":"张三",` +
	`"order_id":"ord-1001","client_ver":"1.4.2"}`

func TestApply(t *testing.T) {
	out := string(Apply([]byte(testBody)))
	if strings.Contains(out, "张三") || strings.Contains(out, "11010119900307777X") ||
		strings.Contains(out, "13800138000") {
		t.Fatalf("A、B 组不应留明文：%s", out)
	}
	if !strings.Contains(out, `"name":"***"`) {
		t.Fatalf("A 组应打星：%s", out)
	}
	if !strings.Contains(out, Hash("13800138000")) {
		t.Fatalf("B 组应哈希落盘：%s", out)
	}
	if !strings.Contains(out, "ord-1001") || !strings.Contains(out, "1.4.2") {
		t.Fatalf("C、D 组应原样保留：%s", out)
	}
}

func TestApplyNonJSON(t *testing.T) {
	raw := []byte("not json")
	if got := Apply(raw); string(got) != string(raw) {
		t.Fatalf("非 JSON 应原样返回，实为 %q", got)
	}
}

func TestHashStable(t *testing.T) {
	if Hash("13800138000") != Hash("13800138000") {
		t.Fatal("同值应同摘要")
	}
	if Hash("13800138000") == Hash("13800138001") {
		t.Fatal("异值应异摘要")
	}
}

func TestGroupOf(t *testing.T) {
	if GroupOf("name") != "A" || GroupOf("phone") != "B" ||
		GroupOf("order_id") != "C" || GroupOf("referer") != "D" {
		t.Fatal("分组归属不对")
	}
	if GroupOf("unknown") != "" {
		t.Fatal("未分组字段应返回空串")
	}
}
