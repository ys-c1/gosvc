#!/usr/bin/env python3
"""压缩炸弹实验：证明解压体积与压缩包大小无关、流式计数可及时中断、反解上限区间。

用法: python3 -I scripts/zipbomb_demo.py <实验根目录>
四组用例: (2MiB, 10x) (2MiB, 1000x) (50MiB, 10x) (50MiB, 1000x)
"""
import os
import shutil
import sys
import threading
import time
import zipfile

MIB = 1 << 20
GIB = 1 << 30

# 业务假设: 最大合法解压内容 M = 100 MiB, 上限取下界(最保守)
MAX_LEGIT = 100 * MIB
LIMIT = MAX_LEGIT
EXTRACT_CHUNK = 1 * MIB          # 流式解压的读块, 决定中断粒度
CONCURRENCY = 4                  # 假设最大并发解压数
SAFETY = 0.5                     # 磁盘安全余量系数

CASES = [
    ("A",   2 * MIB,   10),
    ("B",   2 * MIB, 1000),
    ("C",  50 * MIB,   10),
    ("D",  50 * MIB, 1000),
]


def fmt(n):
    if n >= GIB:
        return f"{n / GIB:.2f} GiB"
    return f"{n / MIB:.2f} MiB"


def make_chunk(ratio, size=MIB):
    """构造压缩比约为 ratio 的块。

    ratio 小: 掺 1/ratio 随机字节(不可压缩), 压缩体积 ~= 随机部分。
    ratio 大(>=500): 纯重复字节, 由 deflate 行程编码逼近其 ~1030x 极限。
    """
    if ratio >= 500:
        return b"A" * size
    n_rand = max(1, size // ratio)
    return os.urandom(n_rand) + b"A" * (size - n_rand)


def build_archive(path, target_bytes, chunk):
    """流式写入, 直到压缩包落盘体积达到目标。返回(原始字节数, 耗时)。"""
    t0 = time.monotonic()
    raw_in = 0
    fd = open(path, "wb")
    try:
        zf = zipfile.ZipFile(fd, "w", zipfile.ZIP_DEFLATED, compresslevel=6)
        w = zf.open("payload.bin", "w", force_zip64=True)
        while True:
            w.write(chunk)
            raw_in += len(chunk)
            fd.flush()
            if os.fstat(fd.fileno()).st_size >= target_bytes:
                break
        w.close()
        zf.close()
    finally:
        fd.close()
    return raw_in, time.monotonic() - t0


def meta_sizes(archive):
    """从 zip 中央目录读声明的压缩/解压体积(不落盘)。"""
    with zipfile.ZipFile(archive) as zf:
        return sum(i.compress_size for i in zf.infolist()), \
               sum(i.file_size for i in zf.infolist())


def count_decompressed(archive, chunk=8 * MIB):
    """完整解压一遍只计数不落盘: 证明声明的解压体积是真实可达的。返回(字节数, 耗时)。"""
    total = 0
    t0 = time.monotonic()
    with zipfile.ZipFile(archive) as zf:
        for info in zf.infolist():
            if info.is_dir():
                continue
            with zf.open(info) as src:
                while True:
                    buf = src.read(chunk)
                    if not buf:
                        break
                    total += len(buf)
    return total, time.monotonic() - t0


class DiskMonitor(threading.Thread):
    """后台采样磁盘已用量, 记录峰值。"""

    def __init__(self, path, interval=0.01):
        super().__init__(daemon=True)
        self._path = path
        self._interval = interval
        self._stop = threading.Event()
        self.samples = 0
        self.peak = shutil.disk_usage(path).used

    def run(self):
        while not self._stop.is_set():
            used = shutil.disk_usage(self._path).used
            if used > self.peak:
                self.peak = used
            self.samples += 1
            time.sleep(self._interval)

    def stop(self):
        self._stop.set()


def extract_with_limit(archive, dest_dir, limit):
    """边解压边计数, 超过 limit 立即中断并清理残文件。

    先计数后写盘: 磁盘占用始终 <= limit, 代价是已解压部分的算力被丢弃。
    """
    os.makedirs(dest_dir, exist_ok=True)
    base_used = shutil.disk_usage(dest_dir).used
    mon = DiskMonitor(dest_dir)
    mon.start()
    t0 = time.monotonic()
    decompressed = 0   # 已解压(消耗 CPU)的字节
    on_disk = 0        # 实际落盘的字节
    aborted = False
    try:
        with zipfile.ZipFile(archive) as zf:
            for info in zf.infolist():
                if info.is_dir():
                    continue
                dest = os.path.join(dest_dir, "out_" + os.path.basename(info.filename))
                with zf.open(info) as src, open(dest, "wb") as dst:
                    while True:
                        buf = src.read(EXTRACT_CHUNK)
                        if not buf:
                            break
                        decompressed += len(buf)
                        if decompressed > limit:
                            aborted = True
                            break
                        dst.write(buf)
                        on_disk += len(buf)
                if aborted:
                    os.remove(dest)   # 清理半成品
                    break
    finally:
        mon.stop()
        mon.join()
    elapsed = time.monotonic() - t0
    end_used = shutil.disk_usage(dest_dir).used
    return {
        "aborted": aborted,
        "decompressed": decompressed,
        "on_disk": on_disk,
        "elapsed": elapsed,
        "disk_peak_delta": mon.peak - base_used,
        "disk_end_delta": end_used - base_used,
        "samples": mon.samples,
    }


def main():
    root = sys.argv[1]
    os.makedirs(root, exist_ok=True)
    free = shutil.disk_usage(root).free

    print("=" * 100)
    print("压缩炸弹实验: 解压体积与压缩包大小无关 / 流式计数中断 / 上限区间反解")
    print("=" * 100)
    print(f"实验根目录: {root}")
    print(f"当前磁盘可用: {fmt(free)}")
    print(f"解压上限 L = {fmt(LIMIT)} (= 最大合法内容 M), 读块 = {fmt(EXTRACT_CHUNK)}\n")

    results = []
    for name, target, ratio in CASES:
        case_dir = os.path.join(root, f"case_{name}")
        os.makedirs(case_dir, exist_ok=True)
        archive = os.path.join(case_dir, "bomb.zip")
        chunk = make_chunk(ratio)

        print(f"--- 用例 {name}: 目标压缩包 {fmt(target)}, 目标压缩比 {ratio}x ---")

        # 1) 造压缩包
        raw_in, gen_t = build_archive(archive, target, chunk)
        arc_size = os.path.getsize(archive)
        print(f"[生成] 压缩包 {fmt(arc_size)} (原始输入 {fmt(raw_in)}, 耗时 {gen_t:.1f}s)")

        # 2) 元数据声明的体积(不解压即可读)
        c_size, u_size = meta_sizes(archive)
        print(f"[元数据] 声明解压体积 {fmt(u_size)}, 声明压缩比 {u_size / c_size:.0f}x")

        # 3) 完整解压只计数: 证明声明体积真实可达
        counted, cnt_t = count_decompressed(archive)
        real_ratio = counted / arc_size
        print(f"[全量解压计数] 实际解压 {fmt(counted)} (耗时 {cnt_t:.1f}s, "
              f"{counted / cnt_t / MIB:.0f} MiB/s), 实际压缩比 {real_ratio:.0f}x")

        # 4) 带上限的流式解压 + 磁盘监控
        r = extract_with_limit(archive, os.path.join(case_dir, "extract"), LIMIT)
        verdict = "中断" if r["aborted"] else "通过"
        print(f"[限压解压] 上限 {fmt(LIMIT)} -> {verdict}; "
              f"已解压(浪费算力) {fmt(r['decompressed'])}, 落盘 {fmt(r['on_disk'])}, "
              f"磁盘峰值增量 {fmt(r['disk_peak_delta'])}, 结束后增量 {fmt(r['disk_end_delta'])}, "
              f"耗时 {r['elapsed']:.2f}s")
        if r["aborted"]:
            overshoot = (counted - LIMIT) / LIMIT * 100
            waste = r["decompressed"] / counted * 100
            print(f"  [超限] 压缩比 {real_ratio:.0f}x, 上限 {fmt(LIMIT)}, "
                  f"内容超上限 {overshoot:.0f}%, 浪费算力占全量解压 {waste:.1f}%")
        print()

        results.append({
            "case": name, "archive": arc_size, "target_ratio": ratio,
            "meta_size": u_size, "counted": counted, "real_ratio": real_ratio,
            **r,
        })

    # 汇总表
    print("=" * 100)
    print("汇总: 解压体积 vs 磁盘监控")
    print("=" * 100)
    hdr = (f"{'用例':<6}{'压缩包':>11}{'目标比':>8}{'实际比':>8}{'实际解压体积':>14}"
           f"{'上限':>12}{'判定':>6}{'磁盘峰值增量':>14}{'峰值/上限偏差':>14}")
    print(hdr)
    for r in results:
        dev = (r["disk_peak_delta"] - LIMIT) / LIMIT * 100
        print(f"{r['case']:<6}{fmt(r['archive']):>11}{r['target_ratio']:>7}x"
              f"{r['real_ratio']:>7.0f}x{fmt(r['counted']):>14}"
              f"{fmt(LIMIT):>12}{'中断' if r['aborted'] else '通过':>6}"
              f"{fmt(r['disk_peak_delta']):>14}{dev:>+13.1f}%")

    # 上限区间反解
    print()
    print("=" * 100)
    print("解压上限 L 的可用区间反解")
    print("=" * 100)
    l_max = SAFETY * free / CONCURRENCY - EXTRACT_CHUNK
    print(f"约束1 (合法内容不被误杀):  L >= M = {fmt(MAX_LEGIT)}")
    print(f"约束2 (并发 C={CONCURRENCY} 路解压不撑爆磁盘, 安全余量 {SAFETY}):")
    print(f"      C * (L + chunk) <= SAFETY * 可用磁盘")
    print(f"      L <= {SAFETY} * {fmt(free)} / {CONCURRENCY} - {fmt(EXTRACT_CHUNK)} = {fmt(l_max)}")
    print(f"=> 可用区间: L ∈ [{fmt(MAX_LEGIT)}, {fmt(l_max)}]")
    print(f"   区间下界由最大合法内容 M 决定; 区间非空 <=> 可用磁盘 >= C*(M+chunk)/SAFETY "
          f"= {fmt(int(CONCURRENCY * (MAX_LEGIT + EXTRACT_CHUNK) / SAFETY))}")
    print(f"   本实验取下界 L = M = {fmt(LIMIT)} (最保守, 磁盘成本最小)")


if __name__ == "__main__":
    main()
