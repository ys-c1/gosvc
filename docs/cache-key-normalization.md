# 商品筛选缓存键规范化分析

## 1. 问题与根因

线上反馈：同一组商品筛选条件，仅参数排列顺序不同，就被当成全新页面，缓存从不命中。

根因：缓存键直接取 HTTP 查询串原文（`RawKey(query) = query`）。查询串是键值对的一种
**线性编码**，字段先后属于编码层的偶然因素，不携带过滤语义。以原文为键意味着等价类
`{同一组字段值的全部排列}` 被错误地拆成多条互不相干的键，语义相同却各回源一次。

## 2. 证明：参数顺序与语义无关，键必须在序列化之前规范化

### 2.1 语义论证

筛选接口的语义由解析后的映射 `字段 → 值` 决定：

```
cat=phone&brand=acme&sort=price_asc&page=2
```

处理器实际消费的是集合 `{cat:phone, brand:acme, sort:price_asc, page:2}`。无论字段
以什么次序出现，`url.ParseQuery` 解析后得到的映射完全相同，过滤条件、排序方向、页码
全部一致，因此响应必然一致。顺序信息在解析后即被丢弃，不参与任何业务判断。

### 2.2 形式论证

设查询串为有序对序列 `q = [(k₁,v₁),…,(kₙ,vₙ)]`，解析函数 `P(q)` 输出无序映射。
对任意排列 `π`：

- 解析不变性：`P(π(q)) = P(q)`，HTTP 查询语法（RFC 3986 形式 + form 编码）不赋予
  字段先后任何语义；
- 回源函数只依赖解析结果：`Origin(q) = F(P(q))`，故 `Origin(π(q)) = Origin(q)`；
- 缓存正确的前提是键与语义等价类一致：`Key(q₁)=Key(q₂) ⇔ P(q₁) 与 P(q₂) 过滤语义相同`。

原始查询串不满足该前提（顺序不同则键不同），所以键必须先经解析、规范化，再序列化。
规范化函数 `N` 的契约为：

```
P(q₁) 与 P(q₂) 语义等价  ⇒  N(q₁) = N(q₂)     （可靠性：不拆碎等价类）
P(q₁) 与 P(q₂) 语义不同  ⇒  N(q₁) ≠ N(q₂)     （完备性：不合并不同语义）
```

### 2.3 代码证据

- `internal/filterkey/filterkey_test.go::TestOrderIrrelevance`：三组顺序组合（见 §3.2）
  规范化后得到**同一个键** `brand=acme&cat=phone&page=2&sort=price_asc`。
- `TestAllPermutations`：对四个字段的全部 **4! = 24 种排列**穷举，规范化后只产生
  **1 个**键（可靠性）。
- `TestRawKeyFragments`：同样的 3 个查询串用原始键产生 **3 条**碎片，复现缺陷。
- `TestDifferentValuesDifferentKeys`：任一参数取值改变（page 2→3、cat phone→laptop）
  键随之改变，证明规范化不合并不同语义（完备性）。

## 3. 规范化规则集合

### 3.1 规则条数 = 键控字段数

商品筛选中影响缓存键的参数字段共 **4 个**，因此规则共 **4 条**，每字段一条：

| 规则 | 字段 | 默认值（缺省/空值补齐） | 值规范化 |
|------|------|--------------------------|----------|
| R1 | `cat`（类目） | `all` | 去首尾空白 |
| R2 | `brand`（品牌） | `all` | 去首尾空白 |
| R3 | `sort`（排序） | `default` | 去首尾空白 |
| R4 | `page`（页码） | `1` | 整数规范形：`Atoi` 后重格式化，消除前导零/正号/空白差异；不可解析则保留原值交处理器校验 |

与字段规则正交的**通用机制**（不计入规则条数，因为它们不对应任何具体字段）：

1. 按 `application/x-www-form-urlencoded` 解析（百分号解码、`+` 转空格）；
2. 白名单过滤：仅上述 4 个键控字段入键，`utm_source` 等非键控参数丢弃
   （见 `TestNonKeyFieldsIgnored`）；
3. **输出按字段名字典序固定位次**（`brand,cat,page,sort`）——这是消除顺序差异的
   关键一步，位次规则独立于任何单字段，故不增加规则条数；
4. 同字段多值各自规范化后按字典序排序、逗号连接（见 `TestMultiValueDeterministic`）；
5. 统一 `url.QueryEscape` 转义后序列化。

### 3.2 示例参数（4 个）与顺序组合（3 组）

示例参数：`cat=phone`、`brand=acme`、`sort=price_asc`、`page=2`。

| 组合 | 查询串 | 规范化键 |
|------|--------|----------|
| A（规范序） | `cat=phone&brand=acme&sort=price_asc&page=2` | `brand=acme&cat=phone&page=2&sort=price_asc` |
| B（完全逆序） | `page=2&sort=price_asc&brand=acme&cat=phone` | 同上 |
| C（打乱序） | `brand=acme&page=2&cat=phone&sort=price_asc` | 同上 |

三组查询串字面不同，规范键完全相同；原始键则是 3 个不同字符串。

## 4. 四组访问方式的命中率核对

实验代码：`internal/filtercache/filtercache_experiment_test.go::TestFourGroups`。
每组 12 次访问；回源结果按规范化键构造（顺序不同回源结果相同，符合 §2）。
逐条日志由 `filtercache.Cache.PrintLog` 输出，测试内另对每条日志做
"命中标记 ⇔ 该键此前出现过" 的一致性断言。

| 组 | 键构造 | 访问方式（12 次） | 命中 | 不命中 | 命中率 |
|----|--------|--------------------|------|--------|--------|
| G1 | 规范化键 | 单顺序：A×12 | 11 | 1 | **91.67%** |
| G2 | 原始键 | 单顺序：A×12 | 11 | 1 | **91.67%** |
| G3 | 规范化键 | 三组顺序：A/B/C 各 4 | 11 | 1 | **91.67%** |
| G4 | 原始键 | 三组顺序：A/B/C 各 4 | 9 | 3 | **75.00%** |

### 4.1 不命中逐条核对（与缓存日志一一对应）

**G1/G2/G3 的唯一不命中**：各组第 1 次访问（冷启动 MISS-COLD），参数组合 A，
属任何缓存策略都无法避免的首次回源；此后 11 次全部命中。G3 中 B、C 首次出现时
（#02、#03）即命中，直接证明规范化把三组顺序收敛到同一键。

**G4 的 3 次不命中**（日志 #01/#02/#03，全部为 MISS-COLD）：

| 序号 | 参数组合 | 原始键（碎片） | 涉及规则 | 占比 |
|------|----------|-----------------|----------|------|
| #01 | A：`cat=phone&brand=acme&sort=price_asc&page=2` | `cat=phone&brand=acme&sort=price_asc&page=2` | 冷启动，不可避免 | 1/12 = 8.33% |
| #02 | B：`page=2&sort=price_asc&brand=acme&cat=phone` | `page=2&sort=price_asc&brand=acme&cat=phone` | R1–R4 未在序列化前应用，字段位次未固定，同义查询被当成新键 | 1/12 = 8.33% |
| #03 | C：`brand=acme&page=2&cat=phone&sort=price_asc` | `brand=acme&page=2&cat=phone&sort=price_asc` | 同上 | 1/12 = 8.33% |

### 4.2 占比偏差

- **G4 vs G3（同流量、唯一变量是键构造）**：命中率 75.00% vs 91.67%，
  偏差 **−16.67 个百分点**，恰为 2 个可避免碎片各占 8.33% 之和；不命中率
  25.00% vs 8.33%，放大到 3 倍。
- 碎片数随顺序组合数线性增长：N 种排列即 N 条键，回源量放大 N 倍；
  实际流量中排列远不止 3 种，偏差比实验值更大。
- G1 = G2 = G3 = 91.67% 说明：规范化键在单顺序流量下无回退，在多顺序流量下
  把命中率修复到与单顺序相同的理论上限（仅剩冷启动一次不命中）。

## 5. 修复落点

缓存键构造统一走 `filterkey.Normalize(rawQuery)`，禁止再以原始查询串为键：

```go
key, err := filterkey.Normalize(req.RawQuery) // 解析 → R1..R4 → 字典序序列化
resp, hit := cache.Get(group, req.RawQuery, key, originFunc)
```

新增字段时只需在 `filterkey.Fields` 增加一条规则，规则条数始终等于键控字段数；
位次、转义、多值排序由通用机制保证，无需调用方处理。

## 6. 复现

```
go test ./internal/filterkey/ -v          # 24 排列穷举、规则、默认值、多值
go test ./internal/filtercache/ -v        # 四组对照实验 + 逐条缓存日志
```
