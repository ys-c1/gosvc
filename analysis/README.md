# analysis/ —— 金额字段元/分同名歧义的证明与四组调用方对账

主报告：[`REPORT.md`](REPORT.md)。结论、证明、双写字段集合与对账明细表都在里面。

## 一键复现

```bash
make test     # vet + 全部 Go 测试（命题恒等式、字段集合、对账数字、报告要点都有断言）
make recon    # 生成调用日志并重放对账，刷新 out/
```

或分步：

```bash
go run ./analysis/cmd/gencalldata        # data/scenario.json -> data/call-log.jsonl（621 行，确定性）
go run ./analysis/cmd/amountrecon        # 读 data/ 三份输入，写 out/ 四份产物
go test ./internal/amountv/ -v            # 只跑金额单位包的 8 个测试
```

## 目录

- `../internal/amountv/`：核心包。单位换算、字段目录、双写/事故/硬改名报文、日志重放、命题验证、对账比对。
- `data/fields.json`：字段目录，`semantic_changed=true` 的两个字段 `amount`、`refund_amount` 即过渡期双写集合。
- `data/scenario.json`：四组调用方的确定性场景规格（题面参数：示例跨版本数 3 与 10，语义变更字段 2 个）。
- `data/call-log.jsonl`：由生成器展开的 621 行调用日志（已提交，测试校验与规格一致）。
- `data/reconciliation.json`：独立的 68 条结算对账台账票（按业务单号去重）。
- `cmd/gencalldata/`、`cmd/amountrecon/`：两个命令。
- `out/`：机器生成的 `metrics.json`、`reconciliation-table.md`、`discrepancy-rows.md`、`dual-write-examples.json`。

## 换成真实数据

把 `data/call-log.jsonl` 换成网关/访问日志导出（列结构见 `amountv.Observation` 的 JSON tag），把 `data/reconciliation.json` 换成结算对账导出（`amountv.Ledger`），字段目录按实际合同修订后重跑 `amountrecon` 即可；报告第 4、5 节给了口径和接入说明。
