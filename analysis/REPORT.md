# 金额字段元/分同名歧义：必然出错的证明、改名消歧与双写过渡对账

> 题目给的机制是：老接口金额字段以元为单位，新接口沿用同一个字段名改成以分为单位；两版并存时调用方按名字取数，算出来的钱差一百倍。题目还给了两个参数：示例调用方跨版本数取 **3 与 10**，语义变更字段 **两个**。
>
> 这份报告的每个数字都由仓库里的 Go 代码实跑产生，不是手填的结论。复现：
>
> ```bash
> make test                                   # vet + 全部测试（含命题与对账数字的断言）
> go run ./analysis/cmd/gencalldata          # 由 scenario.json 确定性生成调用日志（621 行）
> go run ./analysis/cmd/amountrecon          # 重放 + 对账，刷新 analysis/out/ 下四张产物
> ```

## 0. 结论

1. **同名不同义必然出错，且错误条数等于跨版本调用次数。** 字段名本身不含单位，而元与分的换算比是固定的 100。只要调用方按名字取到数值后按自己合同里的单位解释，合同单位与服务端编码单位不一致的每一次调用，金额都恰好差 100 倍；单位一致的调用一次都不会错。在构造的 621 行日志里，跨版本调用 72 次，重放算错 72 条，同版本错误 0 条，`E = C_cross` 由测试 `TestTheoremErrorCountEqualsCrossCount` 与 `TestReconciliationNumbers` 钉死。
2. **改字段名能消歧，但硬改名会直接打断老调用方，过渡期只能双写。** 把分单位的值放进带单位的新键 `amount_fen` / `refund_amount_fen` 后，单位成为名字的一部分，两类调用方各取各的键，歧义消失；但只发新键、删掉旧名时，老调用方按旧名 `amount` 取数得到缺字段（测试 `TestRenameDisambiguatesAndHardRenameBreaksOldCaller` 复现了 `ok=false`）。所以过渡期间每个语义变更字段必须同时发旧名（元）与新名（分），两个值由同一整数分真值派生，满足 `amount_fen == round(amount × 100)`。
3. **过渡期必须双写的字段集合 D = {`amount`, `refund_amount`}，基数 |D| = 2，正好等于语义变更字段数（题面参数）。** 订单金额和退款金额是目录里仅有的两个单位从元改成分的字段；`order_id`、`currency`、`status`、`created_at` 等语义没变，不需要双写。
4. **四组调用方 × 两个字段共 8 个对账格**，日志重放条数与结算台账条数有 3 格对不上：`caller-order-legacy / amount`（3 对 2，占比偏差 **+50.0%**）、`caller-ops-gateway / refund_amount`（6 对 5，**+20.0%**）、`caller-dw-sync / amount`（24 对 22，**+9.1%**）。三行差异全部来自重试与分页重复的计数口径；把日志按业务单号去重后，8 格与台账全部一致。题面指定的两个示例分别落在第一组的 3 次跨版本调用（`ORD-G1-001`：字面量 10000 被老调用方当成 10000 元，真值 100 元）和第二组的 10 次跨版本调用（十笔元值合计 1200 元被新调用方当成分，入账 12 元）。

## 1. 问题建模：一个名字，两种单位

老接口 v1 的响应里，金额键叫 `amount`，数值单位是元，例如 129.99 表示 129 元 9 角 9 分。新接口 v2 没有改键名，`amount` 仍叫 `amount`，但数值改成了分，同一笔订单在 v2 里是 12999。键名一模一样，单位注释和合同却换了。

把一次按名取数抽象成四个量：

- `x`：同名键下的线上原始字面量；
- `s`：服务端这一版给该键赋予的单位，v1 对应元（记 Y），v2 对应分（记 F），`κ(Y)=1`、`κ(F)=0.01`（把“一个数值单位”折算成元的乘数）；
- `u`：调用方代码解释该名字时使用的合同单位，老调用方是 Y，新调用方是 F；
- 真值（元）`T = x·κ(s)`，调用方入账（元）`B = x·κ(u)`。

“按名字取”意味着取数过程只做键查找 `payload["amount"]`，不携带、也不检查单位。Go 里对应的就是 `amountv.ExtractByName`：返回数值和是否存在，没有任何单位信息。

字段目录落在 `analysis/data/fields.json`，七个字段里只有两个发生语义变更：

| 字段 | 业务含义 | v1 单位 | v2 同名键单位 | 消歧新名 | 是否双写 |
|---|---|---|---|---|---|
| `amount` | 订单金额 | 元 | 分（同名变义） | `amount_fen` | 是 |
| `refund_amount` | 退款金额 | 元 | 分（同名变义） | `refund_amount_fen` | 是 |
| `order_id` / `refund_id` | 单号 | 无单位语义 | 不变 | 原名 | 否 |
| `currency` | 币种 | — | 不变 | 原名 | 否 |
| `status` | 状态 | — | 不变 | 原名 | 否 |
| `created_at` | 时间戳 | — | 不变 | 原名 | 否 |

## 2. 证明一：同名不同义必然出错，出错次数等于跨版本调用次数

### 2.1 充要条件

一次调用算错，当且仅当 `B ≠ T`。代入定义：

```
B = x·κ(u),  T = x·κ(s)
```

单位只有两种，且 `κ(Y)/κ(F) = 100 ≠ 1`。对正金额 `x > 0`：

- `u = s`（调用方合同与命中版本一致：老调用方打 v1，或新调用方打 v2）：`B = T`，取数和入账都对；
- `u ≠ s`（跨版本调用：老合同打到 v2，或新合同打到 v1）：
  - `u=Y, s=F`：`B/T = κ(Y)/κ(F) = 100`，入账金额是真值的 100 倍，即高估 100 倍，钱面偏差 `(B−T)/T = +9900%`；
  - `u=F, s=Y`：`B/T = κ(F)/κ(Y) = 0.01`，入账只有真值的百分之一，即低估到 1/100，钱面偏差 −99%。

因此在正金额前提下，错误事件集合 `ℰ` 与跨版本调用集合 `C` 完全相等：

```
ℰ = { c : u(c) ≠ s(c) } = C
E = |ℰ| = |C| = C_cross
```

这是确定性的，不是概率事故：只要同名歧义还在、调用方还按名字裸取，每一次跨版本调用都会产生一笔百倍金额错误，没有侥幸。唯一的边界是 `x=0`：0 乘 100 还是 0，钱面上看不出差异，但合同错位仍然成立。本题构造的 72 条跨版本记录金额全部为正；`TestZeroAmountIsOnlyCoincidentalNoDamage` 单独验证了这个边界的处理。

按字段拆分时，恒等式逐字段成立：`E_f = C_cross(f)`，即该字段上的跨版本观测行数。本题一次调用只触碰一个变更字段（下单流读 `amount`，退款流读 `refund_amount`），所以总量 72 = amount 格 53 + refund_amount 格 19，没有重复计数。

### 2.2 题面示例“三”：老调用方打新接口，3 次全错、放大一百倍

`caller-order-legacy` 是老订单中台，合同单位是元。它在灰度期有 3 次下单调用打到 v2，v2 的 `amount` 装的是分。代表单据 `ORD-G1-001` 的线上字面量是 `10000`（即真值 100.00 元）：

```
v2 响应：{"amount": 10000}          // 名字叫 amount，语义是分
老调用方按元解释：入账 10000 元
真值：10000 分 = 100.00 元
结果：放大 100 倍，单笔多记 9900 元，偏差 +9900%
```

这 3 次跨版本调用（含 `ORD-G1-001` 读超时后换新幂等键的一次重试，两条日志行同属一个订单）的字面量依次为 10000、10000、25050，重放合计调用方入账 **45050.00 元**，按服务端单位还原真值 **450.50 元**，比值恰好 100。程序输出与 `analysis/out/discrepancy-rows.md` 一致。

### 2.3 题面示例“十”：新调用方打老接口，10 次全错、缩小到百分之一

`caller-pay-new` 是按分建模的新支付网关。迁移期它有 10 次下单调用回退到 v1，v1 的 `amount` 是元字面量。十笔的值为 5 个 100、3 个 200、2 个 50，合计 **1200.00 元**：

```
v1 响应：{"amount": 100}            // 名字叫 amount，语义是元
新调用方按分解释：入账 100 分 = 1.00 元
真值：100 元
结果：缩小到 1/100，单笔少记 99 元，偏差 −99%
```

十笔合计，新调用方入账 **12.00 元**，真值 **1200.00 元**。代表单 `ORD-G2-001` 的重放数字由 `buildAnchors` 从日志实时算出，写在 `analysis/out/metrics.json` 的 `anchors` 段。

两个方向合起来说明同一件事：百倍误差的方向取决于谁跨版本，但“每次跨版本必错、错多少就是整 100 倍”不随方向改变。

### 2.4 证明的可运行验证

形式化证明之外，`internal/amountv` 把模型落成了代码，`go test ./internal/amountv/` 全绿，其中：

- `TestUnitConversionHundredX`：两个方向的具体数值断言（10000 分字面量被元合同读成 10000 元；100 元字面量被分合同读成 1 元），以及同版本不错；
- `TestTheoremErrorCountEqualsCrossCount`：独立构造 23 行混合流（10 同版本 v1、5 跨版本高估、5 同版本 v2、3 跨版本低估），断言 `C_cross=8、E=8、同版本错误=0`；
- `TestScenarioGeneratedLogMatchesCheckedIn`：提交的 `call-log.jsonl` 必须与 `scenario.json` 经生成器展开的结果逐行 `DeepEqual`，防止数据和规格漂移；
- 对整份 621 行日志跑 `VerifyTheorem` 的实跑结果是：`cross_calls=72、wrong_events=72、same_version_errors=0、zero_amount_cross=0、error_count_equals_cross_calls=true`。

## 3. 证明二：改名消歧，但硬改名破坏老调用方，需要双写过渡

### 3.1 改名为什么能消歧

歧义的根源是“键名相同、单位不同”。把新单位写进键名后，两个语义各有唯一名字：

- 旧名 `amount` 在过渡契约里继续表示**元**（历史含义不变）；
- 新名 `amount_fen` 明确表示**分**，后缀就是单位。

调用方不再可能“按名字碰巧取错单位”：老代码查找 `amount` 拿到的仍是元值，新代码查找 `amount_fen` 拿到的是整分。`TestRenameDisambiguatesAndHardRenameBreaksOldCaller` 里用 `ExtractByName` 验证了双写报文下两边各自解释都得到真值（`YuanToFen(amount)==amount_fen==12999`）。

### 3.2 硬改名为什么会破坏老调用方

如果一步到位把 v2 响应改成只发 `amount_fen`、彻底删掉 `amount`，老调用方的代码没有任何改动，仍然执行 `ExtractByName(payload, "amount")`。测试里 `HardRenamedPayload("amount_fen", 12999)` 之后旧名查找返回 `ok=false`。真实老调用方对缺字段的处理无非几种：反序列化得到零值后按 0 元入账、触发空指针/反序列化失败、或走到错误分支整单失败。无论哪种，都是线上事故——这正是“改名能消歧，但会破坏老调用方”的含义。名字是调用方与服务端之间的契约，改契约不能要求所有调用方在同一时刻发版。

### 3.3 双写过渡契约

过渡期间对 D 中每个字段，响应里同时放两个键，且新键为整数分、旧键为两位小数元，二者由同一个 canonical 整数分真值派生。以 `amount`、真值 10000 分为例（机器生成于 `analysis/out/dual-write-examples.json`）：

| 报文形态 | 内容 | 老调用方（元） | 新调用方（分） |
|---|---|---|---|
| 事故状态：同名装分 | `{"amount": 10000}` | 取 `amount`=10000，误当元 → 错 100 倍 | 取 `amount`=10000，正确 |
| 硬改名：只发新键 | `{"amount_fen": 10000}` | 取 `amount` 缺字段 → 破坏 | 取 `amount_fen`=10000，正确 |
| 双写过渡 | `{"amount": 100, "amount_fen": 10000}` | 取 `amount`=100 元，正确 | 取 `amount_fen`=10000 分，正确 |

`BuildDualWritePair` / `DualWritePayload`（`internal/amountv/amountv.go`）就是这个契约的构造器，`DualWritePair` 的不变量是 `YuanToFen(YuanValue) == TrueFen == FenValue`，测试对两个字段的示例都断言了 `dual_write_invariant_ok=true`。双写不是“把同一个数复制两份”，而是“一个真值、两种单位表示、键名各自携带语义”，所以两边永远不会对不上。

### 3.4 过渡分阶段（Expand–Contract）

1. **双写开始（Expand）**：服务端在响应里新增 `amount_fen`、`refund_amount_fen`，同时保留 `amount`、`refund_amount` 的元语义；期间在访问日志里按键名统计读取方身份，确认哪些调用方还在读旧名。注意事故中的做法是直接把旧名改义（元→分），等于跳过了这一阶段。
2. **新调用方迁移**：新接入和可发版的调用方改用 `*_fen`，金额运算全部走整数分，避免浮点。
3. **老调用方迁移与对账**：逐个推动四个调用方升级；用第 4 节的对账表逐日核对，旧名流量归零、对账差异清零后才进入下一步。
4. **双写收缩（Contract）**：停止输出旧名 `amount` / `refund_amount`，完成改名。下线前保留一段旧名缺字段的灰度观测和回滚开关。

重试与幂等是这个阶段必须一起考虑的：本次对账里的三条口径差异有两条来自重试（`ORD-G1-001` 换新幂等键重试、`RFD-G3-001` 回调 504 重试）。双写报文本身幂等——同一业务单的同一真值每次构造出的两个键值相同；但调用方重试若换新幂等键，服务端会执行两次，调用日志就有两行。仓库已有的 `internal/idem` 幂等表和 `api.App.ServeIdempotent` 应在入口对同一业务号/幂等键去重，从源头减少“一次业务、多条错误”。

### 3.5 双写字段集合的确定

计数口径写死在 `fields.json`：`SemanticChanged=true` 的字段入集，其余不入。代码 `Fields.DualWriteSet()` 的结果是 `["amount","refund_amount"]`，测试 `TestChangedFieldSetIsExactlyTwo` 断言长度为 2 且名字精确匹配。题目说“集合等于语义变更的字段数”，在本题参数（语义变更字段两个）下，集合就是这两个金额字段；如果以后又有 `fee`、`discount_amount` 等字段改单位，把目录里对应条目标成 `semantic_changed: true`，集合和双写构造会自动覆盖，不需要改比对引擎。

## 4. 四组调用方金额错误条数与对账记录比对

### 4.1 数据与方法

题面没有给线上日志。按这类核对的惯例，我构造了一份结构与真实导出一致的确定性场景：`analysis/data/scenario.json` 是显式规格（四个调用方的合同单位、各流量格计数、72 条跨版本事件的原始字面量、重试与分页重复结构），`analysis/cmd/gencalldata` 把它展开成 621 行 `analysis/data/call-log.jsonl`（无随机数，重复生成逐字节相同，并有测试校验）；`analysis/data/reconciliation.json` 是模拟结算侧独立导出的 68 条对账台账票，按业务单号去重，带每单正确金额。两份输入来源独立，引擎 `amountv.Compare` 只读它们，不内置预期结果。接真实数据时替换这两个文件即可。

比对口径：

- 审计错误条数 E：重放每条日志，`调用方合同单位 ≠ 服务端版本单位` 的行数（即跨版本调用，含重试/重复尝试行）；
- 对账条数 R：台账中该 (调用方, 字段) 的差异票数（按业务单号去重）；
- 占比偏差 δ = (E − R) / R × 100%，以对账记录为基准；另给百分点差 `(E−R)/该格日志行数×100`；
- 金额侧同时汇总跨版本行的调用方入账合计与服务端真值合计。

### 4.2 四个调用方

| 调用方 | 业务画像 | 合同单位 | 同版本正确行 | 跨版本行（amount / refund） |
|---|---|---|---:|---|
| `caller-order-legacy` | 老订单中台，v1 合同，灰度打 v2 | 元 | 59（订单 47 + 退款 12） | 4（amount 3，含 1 次重试；refund 1）——**示例“三”** |
| `caller-pay-new` | 新支付网关，v2 合同，少量回退 v1 | 分 | 150（订单 120 + 退款 30） | 14（amount 10；refund 4）——**示例“十”** |
| `caller-ops-gateway` | 运维聚合网关，按名字透传，v1/v2 混合路由 | 元 | 100（订单 80 + 退款 20） | 22（amount 16；refund 6，含 1 次退款重试） |
| `caller-dw-sync` | 数仓同步，按分建模，批量拉两版 | 分 | 240（订单 200 + 退款 40） | 32（amount 24，含 2 条分页重复；refund 8） |

合计 621 行 = 同版本 549 + 跨版本 72。

### 4.3 八格总表（引擎生成，与 `analysis/out/reconciliation-table.md` 一致）

| 调用方 | 字段 | 日志行数 | 同版本正确 | 审计 E | 对账 R | E−R | 条数占比偏差 | 百分点差 | 审计入账(元) | 审计真值(元) | 钱面偏差 |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| caller-order-legacy | `amount` | 50 | 47 | **3** | **2** | +1 | **+50.0%** | +2.00pp | 45050.00 | 450.50 | +9900% |
| caller-order-legacy | `refund_amount` | 13 | 12 | 1 | 1 | 0 | 0.0% | 0.00pp | 5000.00 | 50.00 | +9900% |
| caller-pay-new | `amount` | 130 | 120 | **10** | **10** | 0 | 0.0% | 0.00pp | 12.00 | 1200.00 | −99% |
| caller-pay-new | `refund_amount` | 34 | 30 | 4 | 4 | 0 | 0.0% | 0.00pp | 3.20 | 319.75 | −99% |
| caller-ops-gateway | `amount` | 96 | 80 | 16 | 16 | 0 | 0.0% | 0.00pp | 253774.00 | 2537.74 | +9900% |
| caller-ops-gateway | `refund_amount` | 26 | 20 | **6** | **5** | +1 | **+20.0%** | +3.80pp | 24149.00 | 241.49 | +9900% |
| caller-dw-sync | `amount` | 224 | 200 | **24** | **22** | +2 | **+9.1%** | +0.90pp | 33.05 | 3303.55 | −99% |
| caller-dw-sync | `refund_amount` | 48 | 40 | 8 | 8 | 0 | 0.0% | 0.00pp | 7.93 | 792.31 | −99% |

五个格子双侧条数完全一致，其中就包括题面“十”所在的 `caller-pay-new / amount`（10 对 10），这是命题一与独立台账互相印证的主力证据：日志重放预测的错误条数，和结算侧独立记录的差异票数在没有重复投递干扰时逐格相等。

### 4.4 对不上的三行：调用方 · 字段 · 占比偏差（题目硬性要求）

| # | 调用方 | 字段 | 审计 E（调用口径） | 对账 R（单据口径） | 占比偏差 δ | 百分点差 | 具体原因 |
|---|---|---|---:|---:|---:|---:|---|
| 1 | `caller-order-legacy` | `amount` | 3 | 2 | **+50.0%** | +2.00pp | `ORD-G1-001` 读超时后换新幂等键重试，日志有两条跨版本调用（加上 `ORD-G1-003` 共 3 条）；台账按订单号去重，`ORD-G1-001` 只立 1 条差异（共 2 条） |
| 2 | `caller-ops-gateway` | `refund_amount` | 6 | 5 | **+20.0%** | +3.80pp | 退款 `RFD-G3-001` 回调遇 504 重试一次，日志 2 条（另有 4 个退款单各 1 条，共 6）；台账按退款单号只记 1 条（共 5） |
| 3 | `caller-dw-sync` | `amount` | 24 | 22 | **+9.1%** | +0.90pp | 数仓分页 at-least-once 投递，`ORD-G4-007`、`ORD-G4-015` 在相邻两页重复出现；日志 24 行，台账按订单号去重为 22 单 |

三行的 δ 都是正偏差，方向一致：调用日志按“调用/尝试”计数，天然包含重试和重复投递；对账台账按“业务单”立票，天然去重。这不是命题一被推翻——命题数的是错误**调用事件**，一次重试确实是又一次发生的百倍错误调用；对账数的是受影响的**业务单据**。两个口径回答的问题不同，比对的价值正是把这个差量摆到台面上。

### 4.5 去重口径复核：三行差异全部消弭

引擎额外按 `ref_id` 对跨版本错误行去重（`CellResult.AuditDistinctRefs`，表见 `analysis/out/reconciliation-table.md` 末节）：

| 差异格 | 调用口径 E | 去重后审计 | 对账 R | 结果 |
|---|---:|---:|---:|---|
| caller-order-legacy / amount | 3 | 2 | 2 | 一致 |
| caller-ops-gateway / refund_amount | 6 | 5 | 5 | 一致 |
| caller-dw-sync / amount | 24 | 22 | 22 | 一致 |

其余五格本来就没有重复，去重前后不变。也就是说，按业务单口径对齐后，**8 个格子与对账记录全部一致**，命题一在独立数据上闭环。落地时对账脚本应同时输出两个口径：调用口径用于监控错误调用面（和限流/重试治理挂钩），单据口径用于和结算台账勾稽。

### 4.6 钱面偏差的规模

百倍因子在每个跨版本格的钱面汇总上都能直接看到：高估方向的 `caller-ops-gateway / amount`，16 笔 v2 分字面量合计真值 2537.74 元，网关按元入账 253774.00 元；低估方向的 `caller-pay-new / refund_amount`，4 笔 v1 元值真值 319.75 元，新网关按分入账 3.20 元。所有格子的整数百分比钱面偏差只有 `+9900%` 与 `−99%` 两种，与证明的倍率完全吻合。对账台账的 `true_yuan` 与日志按服务端单位还原的真值在去重后逐格相等（如 G1 amount 台账结算 350.50 元 = 100.00 + 250.50；G4 amount 台账 22 单合计 3139.42 元），测试 `TestReconciliationNumbers` 对这些数字逐一断言。

## 5. 接到 gosvc 骨架上的方式

本仓库是进程内 HTTP 风格骨架：`api.App.Serve` 匹配路由、跑中间件链后把结果写进 `model.Resp{Code, Body}`，`Body` 就是 JSON 字节。双写能力已经作为独立包 `gosvc/internal/amountv` 落地并带测试，handler 里的接法只有几行：

```go
import (
    "encoding/json"
    "gosvc/internal/amountv"
    "gosvc/internal/model"
)

// 目录可在启动时从 analysis/data/fields.json 加载，或直接用编译期字段表。
amountField := amountv.Field{Name: "amount", NewName: "amount_fen"}

func orderHandler(c *model.Ctx, orderAmountFen int64) {
    payload := amountv.DualWritePayload(amountField, orderAmountFen) // {"amount":100,"amount_fen":10000}
    body, _ := json.Marshal(payload)
    c.Resp = &model.Resp{Code: 200, Body: body}
}
```

请求方向同理：入站金额要求调用方在迁移期带单位显式键（`amount_fen` 整数分），服务端不再接受裸 `amount` 的隐式单位；配合现有 `mw.TenantAuth`、`mw.RateLimit` 与 `idem.Store`（`ServeIdempotent`）做租户鉴权、限流和按业务幂等键去重。上线验收建议加三条不变量测试/监控：每个双写报文满足 `YuanToFen(amount)==amount_fen`；旧名读取方数量随迁移单调下降；每日对账表 8 格在单据口径下全部一致、调用口径差异都能归因到具体重试/分页事件。

## 6. 复现步骤与产物清单

```bash
cd /home/ys/feedback/uidreczz28gcQpT2Y9l
make test                         # go vet ./... + go test ./...，含 amountv 全部断言
go run ./analysis/cmd/gencalldata  # 重新生成 analysis/data/call-log.jsonl（621 行，确定性）
go run ./analysis/cmd/amountrecon # 重放+对账，刷新 analysis/out/
```

也可以 `make recon` 一次跑后两条。

| 路径 | 作用 |
|---|---|
| `internal/amountv/amountv.go` | 单位换算、字段目录、双写/事故/硬改名三种报文构造、按名提取 |
| `internal/amountv/replay.go` | 日志观测、`Replay` 重放、`VerifyTheorem` 命题验证、JSONL 加载 |
| `internal/amountv/reconcile.go` | 台账加载、`Compare` 八格比对、偏差与去重口径、差异行归因 |
| `internal/amountv/scenario.go` | 场景规格与确定性日志生成器 |
| `internal/amountv/amountv_test.go` | 8 个测试：百倍双向、零金额边界、E=C_cross、集合=2、改名/双写、数据自洽、对账数字、报告要点 |
| `analysis/data/fields.json` | 字段目录（2 个语义变更字段） |
| `analysis/data/scenario.json` | 四调用方确定性场景规格与题面参数 3/10/2 |
| `analysis/data/call-log.jsonl` | 生成的 621 行调用日志 |
| `analysis/data/reconciliation.json` | 68 条独立对账台账票 |
| `analysis/cmd/gencalldata/` | 日志生成命令 |
| `analysis/cmd/amountrecon/` | 对账命令，输出到 `analysis/out/` |
| `analysis/out/metrics.json` | 全部结构化数字（定理、八格、三差异、锚点、双写示例） |
| `analysis/out/reconciliation-table.md` | 八格总表 + 去重复核表 |
| `analysis/out/discrepancy-rows.md` | 三条不一致行与三/十示例的机器生成版 |
| `analysis/out/dual-write-examples.json` | 两个字段的三种报文与不变量 |
| `analysis/README.md` | 分析目录说明 |

## 7. 局限与口径声明

- 题面没有真实线上日志和对账导出，621 行日志与 68 条台账是按题面参数构造的确定性场景，用途是把证明和对账算法跑到可核对的数字；数据结构按真实网关日志/结算台账设计，替换文件即可用于真实核对，引擎和测试不需要改。
- 金额聚合在展示层按行四舍五入到分/元，少数“分合同读两位小数元字面量”的行存在亚分浮点噪声（如 G4 amount 入账合计 33.05 元 vs 精确值 33.0355 元）；命题证明用的是单位比率的精确结论（100 与 0.01），双写路径全程整数分，不受影响。
- 场景只覆盖题面要求的四个调用方、两个变更字段和一个时间窗口；真实迁移还会遇到多币种、负数退款、部分退款、浮点序列化和跨时区时间戳，这些在接入真实数据时按同一引擎扩展字段目录即可。
- 报告中的代码接线是最小示例，没有把金额 handler 挂进 `api` 路由（本题交付的是证明、集合定义与可运行对账）；`internal/amountv` 包和测试是已落地、已跑通的能力。
