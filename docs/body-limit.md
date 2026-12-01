# 请求体上限（Body Limit）接线契约

本文件是 `artifacts/请求体上限评估报告.md` 的工程配套：把「上限设多少、在哪一层 enforced、
如何对账」固化为 gosvc 的配置与接线约定。实验与数字由 `cmd/bodylab` 一键复现
（`make bodylab` / `make verify`），模型在 `internal/bodylimit`。

## 1. 结论与取值规则

解析行为等价于**先按上限 `L` 切片、再解析切片**：

```
Slice_L(B) = B[:min(len(B), L)]
M > L  ⇒  切片是被截断的报文  ⇒  JSON 解析必然失败（实测 unexpected end of JSON input）
M ≤ L  ⇒  切片即原报文        ⇒  合法报文解析成功
```

因此：

- **零合法截断的充要条件是 `L ≥ M_max`**，`M_max` = API 契约声明的最大合法请求体长度
  （或网关实测长度直方图的最大值 / P99.99 加余量），**不是平均长度**。
- 推荐设置点取 `L* = M_max`（可加固定 δ 覆盖封装与未来字段，就近取网关标准档）。
  示例舰队 `M_max = 256 KiB` → 配 `256 KiB`；`32 KiB`/`128 KiB` 都会切掉合法的
  64/256 KiB 报文（四组实验截断 `[10,0,10,10]`）。
- `L > M_max` 不提升成功率（合法成功率在 `L=M_max` 处已饱和为 100%），只线性增加
  慢请求的连接占用：`t_hold ≈ min(M,L)/b`，以及每连接 `O(L)` 的缓冲内存。
- 资源上界：`L_high = min(b_min·T_hold, MemPerConn, MemBudget/C)`。
  示例预算下可行区间 `[256 KiB, 512 KiB]`。区间下界永远跟随 `M_max` 上移；
  若 `L_high < M_max`，应放宽资源预算，而不是接受合法截断。

截断率配对曲线：`τ(L) = P(M > L) = 1 − F_M(L)`；给定截断率预算 `τ*`，
反解 `L ≥ F_M^{-1}(1−τ*)`。`internal/bodylimit.SweepLimits` / `InvertBudget` 是该计算的
可执行实现，流量混合是显式数据表 `DefaultMix`，接入真实分布时替换即可。

## 2. 两层 enforcement

### 2.1 边缘网关（第一关，拒绝明显超限）

- nginx：`client_max_body_size 256k;`（超限返回 413，默认不把 body 转发上游）。
- Ingress / 云 LB / 自研网关：等价的 body size 限制与 413 口径；
  建议网关日志字段：`request_id、route、limit_bytes、content_length/msg_bytes、
  truncated、status、body_read_ms`。

注意：边缘「按 Content-Length 直接 413、不进解析器」与应用「切片后解析失败」是两个
日志源，计数可能不同（本仓库实验的 edge_reject 对照中，G1/G3/G4 网关各记 10 次 413，
应用解析台账可见 0，跨源偏差各 10）。对账时用 `request_id` 关联，不要混用两个口径的
「截断次数」。

### 2.2 应用侧（第二关，保护解析器与内存）

不要 `io.ReadAll` 整个 body 再判断长度——那样慢请求会先把完整 body 读进内存。
用 `http.MaxBytesReader` 在读路径上强制上限：

```go
func LimitedJSON(next model.Handler, maxBody int64) model.Middleware {
    return func(c *model.Ctx) {
        // 进程内骨架的 Req.Body 若已被读入，可直接用 bodylimit.SliceAtLimit 语义；
        // 真实 HTTP 入口（cmd/gosvc 的 HTTP 适配层）应在 r.Body 上包 MaxBytesReader：
        //
        //   r.Body = http.MaxBytesReader(w, r.Body, maxBody)
        //   dec := json.NewDecoder(r.Body)
        //   if err := dec.Decode(&v); err != nil {
        //       var maxErr *http.MaxBytesError
        //       if errors.As(err, &maxErr) { c.Abort(413); return } // M > L
        //       c.Abort(400)                                            // 截断/非法 JSON
        //       return
        //   }
        next(c)
    }
}
```

边界语义与 `bodylimit.SliceAtLimit` 一致：`MaxBytesReader(w, r.Body, L)` 在 body 超过
`L` 时返回 `*http.MaxBytesError`，即 `M > L` 切断；`M == L` 放行。测试锁定见
`internal/bodylimit/bodylimit_test.go::TestSliceBoundaryConvention`。

## 3. 监控与变更

- 告警按**长度分档的截断率** `τ(L)` 与 413 计数，而不是跨调参窗口比较「大包总数」
  （调大 `L` 会把同一批报文从截断桶重分类到成功大包桶，造成「大包变多」的假象）。
- 调参前后用同一固定流量回放：`go run ./cmd/bodylab --n <N>` 会重算四组计数、
  逐行审计与 10 项声明检查；任一锁定数字被改坏，`cmd/bodylab` 退出码 2，
  `make verify` 失败。
- 新增更大的合法报文类型时：先更新契约 `M_max` → 更新 `DefaultMix`/配置中的长度分布 →
  上调 `L`（区间下界随之移动）→ 补契约测试（新长度必须 200、+1 字节必须 413）。
- 慢发送防护：设置 body 读取空闲/总超时与并发连接槽；`L` 越大，慢速超限请求占用连接的
  时间 `L/b` 越长（实测 256 KiB/s 下 `L` 256KiB→1MiB 使切点占用 1.0s→4.0s）。
- 客户端重试与幂等：413 是确定性拒绝（同体重试仍会被切），不应做无限重试；
  确需重试时配合仓库 `internal/idem` 幂等键去重，避免日志行数与实际请求数偏离。

## 4. 复现产物

```bash
make verify     # vet + 全量测试（含 -count=1）+ bodylab 声明检查
make bodylab    # 仅实验，产物在 artifacts/bodylab/
```

`artifacts/bodylab/`：`gateway-records.jsonl`（80 行真实网关日志）、
`client-records.jsonl`（80 行客户端观测）、`gateway-records.csv`、`groups.csv`、
`reconciliation.json`（含 claims）、`reconciliation.md`（自动对账明细）、
`occupancy.json`（8 场景真实套接字占用）、`interval-scan.json`（曲线与反解）；
实验全文 `artifacts/bodylab.txt`；主报告 `artifacts/请求体上限评估报告.md`。
