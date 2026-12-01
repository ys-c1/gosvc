#!/usr/bin/env python3
"""生成合成的“昵称更新请求”日志，供拒绝率对账使用。

注意：仓库内没有真实线上日志，本脚本只产出结构与真实日志一致的合成数据，
列设计便于直接替换为真实导出。每行一次请求，长度分布在 1..L+2，
其中约含 10~15% 的真实超长请求（字符语义下本就应拒绝）。

列：ts, request_id, lang, field, char_limit, value, char_count, byte_count
"""
import argparse
import csv
import os
import random
from datetime import datetime, timedelta

# 每个语言组的字符池；全部选 BMP/增补平面的单码点字符，rune 数即字数，
# 避免引入组合序列把“码点数”和“用户感知字数”混为一谈。
POOLS = {
    "en":      [chr(c) for c in range(0x41, 0x5B)],                    # A-Z，1 字节
    "cyr":     [chr(c) for c in range(0x0410, 0x0430)],                # 西里尔大写，2 字节
    "ar":      [chr(c) for c in range(0x0621, 0x063B)],                # 阿拉伯文，2 字节
    "zh":      [chr(c) for c in range(0x4E2D, 0x4E2D + 200)],          # CJK 统一表意，3 字节
    "emoji":   [chr(c) for c in range(0x1F600, 0x1F620)],              # Emoji，4 字节
}
GROUPS = ["en", "cyr", "ar", "zh", "emoji"]
FIELDS = [("nickname", 10), ("bio", 20)]


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default="analysis/data/requests.csv")
    ap.add_argument("--per-group", type=int, default=2000, help="每个 (语言组, 字段) 的请求数")
    ap.add_argument("--seed", type=int, default=42)
    args = ap.parse_args()

    rnd = random.Random(args.seed)
    base = datetime(2026, 11, 25, 0, 0, 0)
    rows = []
    rid = 0
    for gi, lang in enumerate(GROUPS):
        pool = POOLS[lang]
        for field, limit in FIELDS:
            for _ in range(args.per_group):
                # 上限 L，采样到 L+2：约 10~15% 落在 L+1、L+2，构成真实超长样本。
                n = rnd.randint(1, limit + 2)
                value = "".join(rnd.choice(pool) for _ in range(n))
                rid += 1
                rows.append([
                    (base + timedelta(seconds=rid * 7)).isoformat(),
                    f"req-{rid:07d}",
                    lang,
                    field,
                    limit,
                    value,
                    n,
                    len(value.encode("utf-8")),
                ])
    rnd.shuffle(rows)

    os.makedirs(os.path.dirname(args.out), exist_ok=True)
    with open(args.out, "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["ts", "request_id", "lang", "field", "char_limit",
                    "value", "char_count", "byte_count"])
        w.writerows(rows)
    print(f"wrote {len(rows)} rows -> {args.out}")


if __name__ == "__main__":
    main()
