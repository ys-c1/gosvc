# 分页同值排序不确定性 —— 可复现实验

对应任务：按评分翻页时第二页第一条与第一页最后一条重复、刷新后恢复；
验证单键排序在同值时不确定、重复/漏读与同分分组大小的守恒关系，
验证补唯一键后的稳定性与索引扩展/写入成本，并完成四组同值比例的访问日志对比。

## 运行

```bash
python3 -I analysis/pagination_proof.py all      # 依次跑 proof/log/analyze/bench
# 或分阶段：
python3 -I analysis/pagination_proof.py proof     # 恒等式证明 + 随机校验 + 复合键稳定性
python3 -I analysis/pagination_proof.py log      # 生成访问日志与 scenarios.json
python3 -I analysis/pagination_proof.py analyze   # 只读日志做对比，出 CSV/MD
python3 -I analysis/pagination_proof.py bench     # SQLite 索引/写入基准
```

纯 Python 标准库 + 标准库 `sqlite3`（实验机 SQLite 3.46.1），无第三方依赖。

## 口径

- 每页 `p = 20`；同值比例 `r = g / p`，`g` 是被 `OFFSET 20` 接缝穿过的同分分组大小。
- 四组：`r = 0.10 / 0.30 / 0.60 / 1.00` → `g = 2 / 6 / 12 / 20`（题目指定的一成、六成在第 1、3 组）；另有 `r=0` 无同值对照。
- 场景布局：接缝分组 G 前后有固定条数的高分组/H、填满页尾的 L0 组，保证切分计数精确；`id` 为唯一键且按创建序递增，规范次序 `(score DESC, id ASC)` 给出无争议参考前 40 条。
- 单键查询模型：每次执行对每个同值组用独立随机排列（SQL 标准不保证同值次序，这是数据库被允许产生的合法结果空间；也对应题设“顺序由数据库随机给，两次查询不一致”）。
- 复合键查询：`(score DESC, id ASC)` 全序，无随机。

## 产物（../artifacts/）

| 文件 | 内容 |
|---|---|
| `proof_result.json` | 43 项自动校验、四组事故账（重/漏/和=g）、5000 次随机配对的 d==m 与均值收敛、复合键 1000 次稳定性 |
| `scenarios.json` | 四组+对照的分组 ID、规范前 40、理论期望/方差 |
| `access_log.jsonl` | 单键访问日志 10010 条请求（4 组+对照 × 1 场最大错位事故 + 1000 场 MC 会话 ×2 请求） |
| `access_log_fixed.jsonl` | 复合键访问日志 2000 条（每组 200 场） |
| `comparison.csv` / `comparison.md` / `comparison_summary.json` | 日志实测重复/漏读 vs 理论值与条数偏差 Δ、z 值 |
| `bench_result.json` | 5 种索引配置 × 7 轮 ×10 万行的写入时延（中位/最快）/吞吐/体积、查询时延、EXPLAIN 计划、稳定性 |
| `fix.sql` | 修复 DDL/查询与键集分页建议 |
| `report.md` | 中文结论报告（主交付物） |

## 重要事实说明

工作区初始没有任何访问日志或评分分页代码（仓库是 `gosvc` 服务骨架，`artifacts/` 仅有 `workspace.json`）。
因此本实验中的访问日志由仿真服务按上述模型生成（JSONL，字段含请求/页/键集/返回 ID），
`analyze` 阶段只读取日志与场景元数据完成对比；这是“用可复现实验产出访问日志并做对账”的完整闭环。
