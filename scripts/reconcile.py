#!/usr/bin/env python3
"""写后读陈旧对账：按复制延迟 1s/10s、从库/主库两种路由，对访问日志逐条判定并汇总。

用法：python3 -I scripts/reconcile.py artifacts/access.log
所有输入数字均来自命令行参数与日志文件，不依赖第三方库。
"""
import sys

READ_SHARE = 0.70          # 题目给定：读请求占总流量 70%
LAGS = (1.0, 10.0)         # 题目给定：示例复制延迟 1s 与 10s


def entity_of(method, path):
    segs = [s for s in path.split("/") if s]
    if len(segs) >= 2 and segs[0] == "orders":
        return "orders:" + segs[1]
    if len(segs) >= 2 and segs[0] == "products":
        return "products:" + segs[1]
    return None


def parse(path):
    writes = {}   # entity -> 提交时间
    reads = []    # (t, entity, age)
    total = 0
    db_reads = 0
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            cols = line.split()
            t, method, p, target = float(cols[0]), cols[1], cols[2], cols[3]
            total += 1
            ent = entity_of(method, p)
            if method == "POST":
                writes[ent] = t
            elif method == "GET" and target != "-":
                db_reads += 1
                age = t - writes[ent] if ent in writes else None
                reads.append((t, ent, age))
    return writes, reads, total, db_reads


def main():
    log = sys.argv[1]
    writes, reads, total, db_reads = parse(log)
    print(f"日志请求总数={total}  其中数据库读={db_reads}  写={len(writes)}  "
          f"写后读同一实体的读={sum(1 for _,_,a in reads if a is not None)}")
    print(f"给定读流量占比={READ_SHARE:.0%}\n")

    # ---- 逐条对账：只列存在前置写的同一实体读 ----
    print("== 逐条陈旧判定（访问日志对账） ==")
    header = f"{'t(s)':>6} {'实体':<11} {'写后年龄(s)':>11}"
    for L in LAGS:
        header += f" | L={L:>4.0f}s 判定/距追平(s)"
    print(header)
    per_lag_stale = {L: 0 for L in LAGS}
    for t, ent, age in reads:
        if age is None:
            continue
        row = f"{t:>6.2f} {ent:<11} {age:>11.2f}"
        for L in LAGS:
            stale = age < L
            if stale:
                per_lag_stale[L] += 1
                row += f" | 陈旧, 还需 {L - age:4.1f}s "
            else:
                row += f" | 新鲜, 延迟 {L:4.1f}s "
        print(row)

    # ---- 四组汇总 ----
    print("\n== 四组陈旧读数汇总 ==")
    print(f"{'组':<22}{'陈旧读数':>8}{'读总数':>8}{'占读比例':>10}"
          f"{'折算全流量(读占70%)':>20}")
    rows = {}
    for L in LAGS:
        stale = per_lag_stale[L]
        ratio = stale / db_reads
        rows[("replica", L)] = ratio
        print(f"{'全部读走从库 L=' + str(int(L)) + 's':<22}{stale:>8}{db_reads:>8}"
              f"{ratio:>9.1%}{ratio * READ_SHARE:>19.1%}")
    for L in LAGS:
        print(f"{'全部读走主库 L=' + str(int(L)) + 's':<22}{0:>8}{db_reads:>8}"
              f"{0:>9.1%}{0:>19.1%}")
        rows[("primary", L)] = 0.0

    # ---- 占比偏差：同路由下 10s 相对 1s ----
    r1, r10 = rows[("replica", 1.0)], rows[("replica", 10.0)]
    print("\n== 占比偏差（10s 组相对 1s 组） ==")
    print(f"走从库：陈旧读占比 {r1:.1%} -> {r10:.1%}，"
          f"绝对偏差 +{(r10 - r1):.1%}（{(r10 - r1) * 100:.1f} 个百分点），"
          f"相对偏差 ×{r10 / r1:.2f}")
    print(f"走从库折算全流量：{r1 * READ_SHARE:.2%} -> {r10 * READ_SHARE:.2%}，"
          f"绝对偏差 +{(r10 - r1) * READ_SHARE * 100:.2f} 个百分点")
    print("走主库：两组均为 0，偏差 0，陈旧读数被 100% 消除")

    # ---- 主库负载模型：总量归一化为 1000 QPS，读 700 / 写 300 ----
    qps, rq, wq = 1000, 1000 * READ_SHARE, 1000 * (1 - READ_SHARE)
    same_entity = sum(1 for _, _, a in reads if a is not None)
    alpha_sample = same_entity / db_reads
    print("\n== 主库负载模型（1000 QPS：读 700 / 写 300） ==")
    print(f"基线（写才走主库）：主库 {wq:.0f} QPS，倍数 1.00×")
    print(f"全部读走主库：主库 {qps:.0f} QPS，倍数 {qps / wq:.2f}×，"
          f"较基线 +{(qps / wq - 1):.0%}（“翻倍”是下限说法）")
    print(f"定向引主（本样本 α={alpha_sample:.1%} 的读属写后读同实体）："
          f"主库 {wq + rq * alpha_sample:.0f} QPS，"
          f"倍数 {(wq + rq * alpha_sample) / wq:.2f}×，陈旧读数 0")
    alpha_double = (1 - READ_SHARE) / READ_SHARE
    print(f"定向引主使主库恰好翻倍所需 α = 写/读 = {alpha_double:.3f} "
          f"（即 {alpha_double:.1%} 的读被引到主库）")
    for alpha in (0.05, 0.10, 0.20):
        factor = (wq + rq * alpha) / wq
        print(f"  稳态示例 α={alpha:.0%}：主库 {wq + rq * alpha:.0f} QPS，"
              f"倍数 {factor:.2f}×，该部分陈旧读 100% 消除")


if __name__ == "__main__":
    main()
