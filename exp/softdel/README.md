# 软删 × 唯一索引实验

复现“软删行仍占名导致同名重建唯一键冲突”，枚举唯一约束方案集合，跑四组同名创建。

| 路径 | 作用 |
| --- | --- |
| `internal/softdel/` | 唯一键执行模型：4 类约束实现、16 个字段组合判定、K−1 冲突曲线 |
| `cmd/softdelcompare/` | 四组（2 方案 × 3/10 次同名创建）驱动，另附 2 个扩展示例组 |
| `exp/softdel/sqlite_lab.py` | 真实 SQLite 跑同一工作负载（DDL 在输出里） |
| `exp/softdel/check.py` | 模型 / SQLite / 操作日志三方比对 |

```sh
go run ./cmd/softdelcompare -out exp/softdel/model-results.json
python3 -I exp/softdel/sqlite_lab.py -out exp/softdel/sqlite-results.json
python3 -I exp/softdel/check.py
```

报告：`artifacts/softdel-report.md`。
