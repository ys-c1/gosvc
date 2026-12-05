# -*- coding: utf-8 -*-
"""一键运行全部四个阶段（数据库已存在则跳过构建）。"""
import os
import runpy
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import common  # noqa: E402

# 阶段 0：建库（500 万 / 8000 万）
for tag, n in common.SIZES.items():
    common.build_database(tag, n)

for mod in ("phase1_rows_vs_match", "phase2_archive",
            "phase3_boundary", "phase4_reconcile"):
    print(f"\n===== RUN {mod} =====", flush=True)
    runpy.run_path(os.path.join(HERE, mod + ".py"), run_name="__main__")
print("\nALL PHASES DONE")
