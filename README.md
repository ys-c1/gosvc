# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

---

## 时区调度重复执行验证（artifacts 实验）

事故命题：日报表凌晨跑了两遍，根因是**无时区的 cron 表达式被调度器按服务器本地
时区解释**，跨时区部署后同一逻辑槽位在不同偏移机器上被分别触发。本仓库新增了
可执行的证明与三方对账：

- `internal/schedtz/`：5 字段 cron 匹配（解释时区显式注入，`nil` 才回退 `time.Local`）、
  日/周/月任务的 `timezone` 必填配置契约与校验、偏移跨度律扫描、报表口径折算；
  单测锁定全部关键结论（`go test ./internal/schedtz/`）。
- `cmd/tzexp/`：端到端实验闸门——读 `artifacts/config/schedules.json`（5 个日/周/月
  任务）与 `artifacts/config/deployment-groups.json`（4 组偏移，含 +8 与 +0），
  生成 132 条调度日志并从磁盘读回逐条复算，产出 20 行对账矩阵、15 行重复偏差
  明细、跨度律、UTC 收敛、口径前移、幂等去重演示，并与 `artifacts/tz_review.json`
  人工契约逐项比对，不符即退出码 1。
- `artifacts/tzbench/oracle_check.py`：仅标准库的独立 Python 预言机（`python3 -I`），
  不读人工契约、不导入 Go，从原始配置与日志独立复算并交叉核对 Go 矩阵。
- 报告：`artifacts/时区调度重复执行验证报告.md`；图：`artifacts/figures/`。

一键复现（仓库根目录）：

```bash
make tz-all          # = make test && go run ./cmd/tzexp && python3 -I artifacts/tzbench/oracle_check.py && python3 artifacts/scripts/make_figures.py
# 或：bash artifacts/scripts/run_all.sh
```

核心结论（审计窗口 2026-11-20..2026-12-03，14 个标称业务日）：

1. 同一表达式 `0 2 * * *` 在 +8 与 +0 机器上的对应触发瞬间恒差 **8 小时**
   （北京 02:00 = 前一日 18:00 UTC；UTC 02:00 = 北京 10:00），五任务皆然；
2. 四组 × 五任务共 **33 个逻辑槽位、132 条日志**，每槽被 4 个偏移组各触发一次，
   时区诱导的额外重复记录 **99 条**；非基准组（+0/+9/−8）的次数偏差为
   `{daily-report:14, daily-sales-summary:14, weekly-attendance:2, weekly-inventory:2, monthly-billing:1}`；
3. 偏移跨度律：1 小时步长扫描下额外重复触发点 `D = 偏移跨度 Δ`（+8↔+0 得 8，
   +8↔+9 得 1，+8↔−8 得 16，全组最大 +9↔−8 得 17），20/20 行成立；
4. 显式统一 UTC 解释后四组瞬间序列完全重合（每槽 4 个不同瞬间 → 1 个），
   时区语义重复消除；同刻多副本再由 `(任务, 业务槽)` 幂等键收敛为 1 次实际执行
   （复用 `internal/idem` 演示：4 副本 → 1 执行 / 3 命中）；
5. 代价：UTC 换算后若报表窗口仍按调度器时区做「触发日−1」，日报口径
   **前移一天**（事故槽正确报表日 2026-12-02 被错算为 2026-12-01，28/28 个日槽一致）；
   正确做法是表达式显式声明时区 + 报表窗口按 `business_timezone` 折算。
6. 必须显式声明时区的配置集合 = 全部 `day/week/month` 任务，本配置中恰为上述 5 个，
   缺失 `timezone` 的日/周/月任务被 `Config.Validate` 拒绝发布。
