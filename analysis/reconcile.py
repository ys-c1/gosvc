#!/usr/bin/env python3
"""把合成（或真实）请求日志与两种校验语义对账，输出四组语言的拒绝率偏差。

线上实现（待修）：按 UTF-8 字节数判定，value 字节数 > char_limit 即拒绝。
正确语义：按字符数（rune/码点）判定，char_count > char_limit 才拒绝。

对每个 (字段, 语言组) 输出：
  total            请求数
  byte_reject%     线上字节校验的拒绝率
  char_reject%     正确字符校验的拒绝率（仅真实超长）
  false_reject%    字符合法却被字节校验拒绝的比例（占该格全部请求）
  pp_gap           byte_reject% - char_reject%，即占比偏差（百分点）
  fr_among_legal%  误拒 / 字符合法请求（对应理论 1-floor(L/b)/L）
  theory_fr%       均匀长度分布下的理论误拒率（同列对照）
"""
import argparse
import csv
import os
from collections import defaultdict

# 语言组 -> 该组每字符的 UTF-8 字节数。真实日志可用 rune 宽度分桶，
# 即对 value 的每个码点按 UTF-8 宽度 1/2/3/4 归类。
GROUP_B = {"en": 1, "cyr": 2, "ar": 2, "zh": 3, "emoji": 4}
ORDER = ["en", "cyr", "ar", "zh", "emoji"]
LABEL = {
    "en": "英语 ASCII(1B)",
    "cyr": "西里尔(2B)",
    "ar": "阿拉伯(2B)",
    "zh": "中文 CJK(3B)",
    "emoji": "Emoji(4B)",
}


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--inp", default="analysis/data/requests.csv")
    ap.add_argument("--summary", default="analysis/data/summary.csv")
    args = ap.parse_args()

    # key=(field, lang) -> 计数器
    stat = defaultdict(lambda: {"n": 0, "byte_r": 0, "char_r": 0,
                                "false_r": 0, "legal": 0, "limit": 0,
                                "bad_width": 0})
    with open(args.inp, newline="", encoding="utf-8") as f:
        for row in csv.DictReader(f):
            lang = row["lang"]
            field = row["field"]
            limit = int(row["char_limit"])
            chars = int(row["char_count"])
            bytes_ = int(row["byte_count"])
            s = stat[(field, lang)]
            s["n"] += 1
            s["limit"] = limit

            # 同时校验数据自洽：字节数应等于字符数乘以该组宽度（同质字符串）。
            if bytes_ != chars * GROUP_B[lang]:
                s["bad_width"] += 1

            legal = chars <= limit          # 正确语义下是否合法
            byte_rej = bytes_ > limit       # 线上行为
            char_rej = not legal
            if legal:
                s["legal"] += 1
                if byte_rej:
                    s["false_r"] += 1
            if byte_rej:
                s["byte_r"] += 1
            if char_rej:
                s["char_r"] += 1

    pct = lambda x, n: 100.0 * x / n if n else 0.0
    header = ("field,char_limit,lang,group,total,byte_reject_pct,char_reject_pct,"
              "false_reject_pct,pp_gap,fr_among_legal_pct,theory_fr_pct,width_mismatch")
    out_lines = [header]

    for field in sorted({k[0] for k in stat}):
        print(f"\n===== 字段 {field} =====")
        print(f"{'语言组':<16}{'请求':>6}{'字节拒绝%':>11}{'字符拒绝%':>11}"
              f"{'误拒%':>9}{'偏差pp':>9}{'合法中误拒%':>13}{'理论%':>8}")
        for lang in ORDER:
            s = stat.get((field, lang))
            if s is None:
                continue
            L, b = s["limit"], GROUP_B[lang]
            theory = (1 - (L // b) / L) * 100.0
            br, cr_ = pct(s["byte_r"], s["n"]), pct(s["char_r"], s["n"])
            fr, gap = pct(s["false_r"], s["n"]), br - cr_
            fr_legal = pct(s["false_r"], s["legal"])
            print(f"{LABEL[lang]:<16}{s['n']:>6}{br:>10.2f}%{cr_:>10.2f}%"
                  f"{fr:>8.2f}%{gap:>8.2f}%{fr_legal:>12.2f}%{theory:>7.1f}%")
            if s["bad_width"]:
                print(f"  ⚠ {s['bad_width']} 行字节数与组宽度不符，需按实际 rune 宽度重新分桶")
            out_lines.append(",".join(map(str, [
                field, L, lang, LABEL[lang], s["n"], f"{br:.2f}", f"{cr_:.2f}",
                f"{fr:.2f}", f"{gap:.2f}", f"{fr_legal:.2f}", f"{theory:.1f}",
                s["bad_width"]])))

    # 汇总：全部字段的误拒规模，以及英语组必须为 0 的不变量。
    total = sum(s["n"] for s in stat.values())
    false_total = sum(s["false_r"] for s in stat.values())
    en_false = sum(s["false_r"] for (fld, lg), s in stat.items() if lg == "en")
    print(f"\n合计请求 {total}，被误拒 {false_total}（{pct(false_total, total):.2f}%）；"
          f"英语组误拒 {en_false}（不变量：1 字节/字时两种语义完全等价，必须为 0）")

    os.makedirs(os.path.dirname(args.summary), exist_ok=True)
    with open(args.summary, "w", encoding="utf-8") as f:
        f.write("\n".join(out_lines) + "\n")
    print(f"摘要已写 -> {args.summary}")


if __name__ == "__main__":
    main()
