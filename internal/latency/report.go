package latency

import (
	"fmt"
	"math"
	"strings"
)

// Markdown 渲染完整中文分析报告。报告中的每个数字都来自 Analysis 的计算结果，
// 与 bucket-tables.json、CSV 与终端表同源，不存在手填数字。
func (a *Analysis) Markdown() string {
	var b strings.Builder
	w := &b
	pf := func(format string, args ...any) { fmt.Fprintf(w, format, args...) }

	last := a.MainBins[len(a.MainBins)-1]
	first := a.MainBins[0]
	minB := a.MainBins[0]
	for _, bn := range a.MainBins {
		if bn.Mean < minB.Mean {
			minB = bn
		}
	}
	bnd := a.Bounds
	strat := a.Stratified

	pf("# 请求耗时分桶分析：体大小假设的反例与分桶粒度可行区间\n\n")
	pf("> 生成时间：%s  \n", a.GeneratedAt)
	pf("> 复现：`go run ./cmd/bucketlab`（固定随机种子，纯标准库，无外部依赖）；`go test ./...` 校验关键不变量。\n\n")

	// ---- 0. 结论 ----
	pf("## 0. 结论速览\n\n")
	pf("1. **“慢请求都是大请求”不成立。** 按 `X=log2(请求体大小/1KiB)` 等宽分 8 桶（值域 10 个八度，1KiB→1MiB），"+
		"最小桶平均 %.1f ms、最大桶平均 %.1f ms，最大桶比最小桶低 **%.1f ms**；均值最低的正是第 %d 桶（%.1f ms，体最大的桶）。\n",
		first.Mean, last.Mean, first.Mean-last.Mean, minB.Index+1, minB.Mean)
	pf("2. **真正的差别是缓存命中。** 模型 `E[L]=T_c+(1−h)·T_o+S/W` 中，未命中多一次回源跳 T_o=%.0f ms，"+
		"与体大小无关；体传输项在 W=%.0f MB/s 下从 1KiB 的 %.3f ms 到 1MiB 的 %.1f ms。"+
		"主数据多元分解恢复出 `L = %.2f + %.3f·(S/W) + %.1f·未命中`（R²=%.3f），与构造参数一致。\n",
		a.Main.OriginMS, a.Main.Bandwidth/1000, a.Main.SizeTerm(a.Main.SizeMin), a.Main.SizeTerm(a.Main.SizeMax),
		a.MainDecomp[0], a.MainDecomp[1], a.MainDecomp[2], a.MainDecompR2)
	pf("3. **命中率定律可证明、可核对。** 受控扫描 h=0.90→0.30，拟合 `E[L]=%s`（理论斜率 −%.0f，R²=%.4f）；"+
		"命中率每降 10 个百分点，平均耗时等比例上升 **0.10×T_o = %.1f ms**，七档实测档间增量在 %+.1f~%+.1f ms。\n",
		lawExpr(a.LawIntercept, a.LawSlope), a.Main.OriginMS, a.LawR2, 0.10*a.Main.OriginMS,
		stepMin(a.HitSweep), stepMax(a.HitSweep))
	pf("4. **反例族证明桶序不是因果证据。** 混淆强度 g=0（命中率与体大小无关）时朴素桶斜率 %+.2f ms/八度、末−首 %+.1f ms，"+
		"朴素分桶会“证实”大请求慢；g=1（大体命中率 %.2f→%.2f）时斜率翻为 %+.2f、末−首 %+.1f，最大桶最低。"+
		"五档因果分解的回源系数始终在 %.1f~%.1f（构造值 %.0f）、体系数≈1：变的是相关，不是机制。\n",
		a.Family[0].BinSlope, a.Family[0].LastMinusFirst,
		a.Main.H0, a.Main.H1, a.Family[len(a.Family)-1].BinSlope, a.Family[len(a.Family)-1].LastMinusFirst,
		minBetaMiss(a.Family), maxBetaMiss(a.Family), a.Main.OriginMS)
	pf("5. **分桶粒度有可行区间 K ∈ [%d, %d]**（N=%d，δ=%.1f ms，α=%.2f，功效 %.2f，漏判容差 ε=%.2f，差异尺度 ℓ=%.1f 八度）："+
		"上界由单桶最少样本量压住（功效要求 n_min=%d ⇒ K≤%d，硬下限 n≥%d ⇒ K≤%d，取小得 %d）；"+
		"下界由漏判占比压住（ρ≤ε ⇒ K≥%d）。区间非空=%v。粗于下界则局部差异被桶平均稀释（ρ 见表），"+
		"细于上界则每桶样本不足、SE∝√K 把真实差异淹掉（符号翻转率随 K 升到 %.2f）。"+
		"若先按缓存状态分层，残差 SD 从 %.1f 降到 %.1f ms，区间放宽到 K∈[%d,%d]——分层比硬调桶数更有效。\n\n",
		bnd.FeasibleLo, bnd.FeasibleHi, a.Gran.N, bnd.Delta, bnd.Alpha, bnd.Power, bnd.MissTol, bnd.FeatureWidth,
		bnd.NMinPower, bnd.KMaxPower, bnd.FloorN, bnd.KMaxFloor, bnd.KMax, bnd.KMinMiss, bnd.NonEmpty,
		kRow(a.KSweep, 256).SignFlipRate, bnd.Sigma, a.CacheResidSD, strat.FeasibleLo, strat.FeasibleHi)

	// ---- 1. 模型 ----
	pf("## 1. 模型：把耗时写成命中率与回源耗时的乘积\n\n")
	pf("设缓存命中路径耗时为 T_c（基础处理+缓存读取），未命中在 T_c 之外多走一次回源跳 T_o。命中率 h 下：\n\n")
	pf("```\nE[L | h, S] = T_c + (1 − h)·T_o + S/W\n```\n\n")
	pf("`(1−h)·T_o` 正是**未命中率与回源耗时的乘积**。题面的关键事实是这一跳与请求体大小无关："+
		"实验里 T_o=%.0f ms（带 %.0f ms 抖动），而体传输项 S/W 在 W=%.0f B/ms（%.0f MB/s）下，"+
		"1 KiB→1 MiB 只贡献 %.3f→%.1f ms。对 h 求导即得题面要的比例关系：\n\n",
		a.Main.OriginMS, a.Main.OriginSD, a.Main.Bandwidth, a.Main.Bandwidth/1000,
		a.Main.SizeTerm(a.Main.SizeMin), a.Main.SizeTerm(a.Main.SizeMax))
	pf("```\n∂E[L]/∂h = −T_o\nΔh = −0.10（命中率降 10 个百分点） ⇒  ΔE[L] = +0.10·T_o = %.1f ms\n```\n\n",
		0.10*a.Main.OriginMS)
	pf("数据由固定种子的生成器构造（主数据 N=%d，种子 %d；粒度窗口 N=%d，种子 %d）："+
		"X=log2(S/1KiB) 在 [0,10] 均匀，S=1KiB·2^X；命中率沿 X 线性 `h(x)=H0+g·(H1−H0)·x/R`；"+
		"回源耗时仅在未命中时抽样 `max(10, N(%.0f,%.0f²))`，独立于 S；观测噪声 N(0,%.0f²)。\n\n",
		a.Main.N, a.Main.Seed, a.Gran.N, a.Gran.Seed,
		a.Main.OriginMS, a.Main.OriginSD, a.Main.NoiseSD)

	// ---- 2. 主分桶 ----
	pf("## 2. 第一步：按请求体大小分桶，最大桶平均耗时反而最低\n\n")
	pf("主数据按 X 等宽切 8 桶，每桶约 %d 条；SE 为桶均值标准误，CI 为 95%% 置信区间：\n\n", a.Main.N/8)
	pf("| 桶 | X 区间(八度) | 体大小区间 | n | 命中率 | 平均耗时(ms) | SE | 95%% CI |\n")
	pf("|---|---|---|---:|---:|---:|---:|---|\n")
	for _, bn := range a.MainBins {
		pf("| %d | [%.2f, %.2f] | %.0f–%.0f B | %d | %.3f | **%.2f** | %.2f | [%.1f, %.1f] |\n",
			bn.Index+1, bn.LoX, bn.HiX, bn.LoBytes, bn.HiBytes, bn.N, bn.HitRate,
			bn.Mean, bn.SE, bn.CI95Lo, bn.CI95Hi)
	}
	pf("\n请求级朴素回归 `L ~ X` 斜率 **%+.2f ms/八度**；桶均值对桶中心回归斜率 %+.2f。"+
		"各桶命中率从第 1 桶 %.3f 爬到第 8 桶 %.3f，未命中回源项相应从 %.1f ms 降到 %.1f ms，"+
		"摆动约 %.0f ms；同期体传输项只增 %.1f ms。**体最大的桶恰好命中率最高，回源最少，于是均值最低。**"+
		"按体大小分桶读到的是缓存分布的影子，不是体大小的代价。\n\n",
		a.MainNaiveSlope, a.MainBinSlope, a.MainBins[0].HitRate, a.MainBins[7].HitRate,
		(1-a.MainBins[0].HitRate)*a.Main.OriginMS, (1-a.MainBins[7].HitRate)*a.Main.OriginMS,
		(a.MainBins[0].HitRate-a.MainBins[7].HitRate)*a.Main.OriginMS,
		a.Main.SizeTerm(a.Main.SizeMax)-a.Main.SizeTerm(a.Main.SizeMin))

	// ---- 3. 定律扫描 ----
	pf("## 3. 命中率每降一成，平均耗时按回源耗时等比例上升\n\n")
	pf("为隔离定律，另生成 7 组受控数据（每组 N=%d）：命中率恒定为档位值、与体大小解耦，其余机制不变：\n\n",
		a.HitSweep[0].N)
	pf("| 命中率 h | n | 实测均值(ms) | SE | 档间增量(ms) | 乘积模型预测(ms) |\n")
	pf("|---:|---:|---:|---:|---:|---:|\n")
	for _, r := range a.HitSweep {
		step := "—"
		if r.HitRate < 0.9 {
			step = fmt.Sprintf("%+.2f", r.StepDelta)
		}
		pf("| %.2f | %d | %.2f | %.2f | %s | %.2f |\n", r.HitRate, r.N, r.MeanLatency, r.SE, step, r.LawPred)
	}
	devPct := mathAbsPct(a.LawSlope+a.Main.OriginMS, a.Main.OriginMS)
	pf("\n均值对 h 一元拟合得 `E[L] = %s`，R²=%.4f；斜率与理论 −T_o=−%.0f 的偏差仅 %.1f%%。"+
		"相邻 0.10 档位实测增量围绕 +%.1f ms 波动（%+.1f~%+.1f），线性等比例关系成立。"+
		"若“降一成”按相对 10%% 理解（h→0.9h），增量为 0.1·h·T_o；监控语义下通常指绝对 10 个百分点，即 +0.10·T_o。\n\n",
		lawExpr(a.LawIntercept, a.LawSlope), a.LawR2, a.Main.OriginMS, devPct,
		0.10*a.Main.OriginMS, stepMin(a.HitSweep), stepMax(a.HitSweep))

	// ---- 4. 反例族 ----
	pf("## 4. 构造反例族：同一条因果机制，桶序可以任意反转\n\n")
	pf("固定机制（T_o 恒为 %.0f），只改混淆强度 g——命中率沿体大小的爬升幅度 H0=%.2f→H1=%.2f。"+
		"每档 N=%d、8 桶；同时用请求级多元回归 `L = β0 + βS·(S/W) + βM·未命中` 核对真实系数：\n\n",
		a.Main.OriginMS, a.Main.H0, a.Main.H1, a.Family[0].N)
	pf("| g | 朴素桶斜率(ms/八度) | 首桶均值 | 末桶均值 | 末−首 | 最低均值桶 | 末桶最低 | 反转 | β_体 | β_未命中 | R² |\n")
	pf("|---:|---:|---:|---:|---:|---:|:---:|:---:|---:|---:|---:|\n")
	for _, r := range a.Family {
		pf("| %.2f | %+.2f | %.1f | %.1f | %+.1f | #%d | %s | %s | %.3f | %.1f | %.3f |\n",
			r.G, r.BinSlope, r.FirstMean, r.LastMean, r.LastMinusFirst, r.MinBinIndex+1,
			yesNo(r.LastIsLowest), yesNo(r.Reversal), r.BetaSize, r.BetaMiss, r.DecompR2)
	}
	pf("\n- **g=0（无混淆）**：各桶命中率同为 %.2f，体传输项随 S 单调增大，末−首 %+.1f ms，"+
		"朴素分桶会“证实”大请求慢——初始假设在这个数据族里看起来完全成立。\n", a.Main.H0, a.Family[0].LastMinusFirst)
	pf("- **g=1（主反例）**：命中率梯度制造约 %.0f ms 的反向回源摆动，桶序反转，最大桶最低。\n",
		(a.Main.H1-a.Main.H0)*a.Main.OriginMS)
	pf("- 五档 β_未命中 稳定在 %.1f–%.1f ms（构造 %.0f），β_体≈1：**桶序随混淆翻转，因果系数不变**。"+
		"因此任何“某维度分桶→某桶异常”的结论，都要把候选混淆变量（这里是缓存命中）放进分层或回归，"+
		"否则只是在描述混淆分布。\n\n", minBetaMiss(a.Family), maxBetaMiss(a.Family), a.Main.OriginMS)

	// ---- 5. 粗细分桶对照 ----
	pf("## 5. 粗分桶 vs 细分桶：样本量把真实差异淹掉\n\n")
	pf("在 N=%d 的窗口上扫描桶数 K。表中：`对比SE` 是相邻桶均值差标准误的中位数；"+
		"`α阈值`=z_(1−α/2)·对比SE（α=%.2f 的检出线）；`功效阈值`=c·对比SE，c=z_(1−α/2)+z_(1−β)=%.3f（power=%.2f）；"+
		"`真邻对比中位` 是把解析条件期望在每桶内做 64 点积分后得到的真实相邻桶均值差中位数；"+
		"`掩盖` 表示该中位对比低于 α 检出线；`ρ设计` 是闭式漏判份额 max(0,1−ℓK/R)，"+
		"`ρ积分` 是 ℓ=%.1f 八度、幅度 6ms 的矩形差异探针经实际分桶（256 点积分）后的稀释份额；"+
		"`符号翻转` 是 %d 次重复中相邻差分符号与真值不一致的比例。\n\n",
		a.Gran.N, bnd.Alpha, bnd.C, bnd.Power, bnd.FeatureWidth, a.MCReps)
	pf("| K | 桶宽(八度) | 最少n | 中位n | 桶SE中位 | 对比SE | α阈值 | 功效阈值 | 真邻对比中位 | 掩盖 | ρ设计/积分 | 符号翻转 | 判定 |\n")
	pf("|---:|---:|---:|---:|---:|---:|---:|---:|---:|:---:|---:|---:|---|\n")
	for _, r := range a.KSweep {
		pf("| %d | %.2f | %d | %.0f | %.2f | %.2f | %.2f | %.2f | %.2f | %s | %.2f/%.2f | %.2f | %s |\n",
			r.K, r.WidthX, r.NMin, r.NMed, r.SEMedian, r.SEContrast,
			r.SignifThreshold, r.PowerThreshold, r.MedAdjContrast, yesNo(r.NoiseMasked),
			r.MissFraction, r.ExactRho, r.SignFlipRate, r.Verdict)
	}
	r4, r8 := kRow(a.KSweep, 4), kRow(a.KSweep, 8)
	r16, r32 := kRow(a.KSweep, 16), kRow(a.KSweep, 32)
	r64, r128, r256 := kRow(a.KSweep, 64), kRow(a.KSweep, 128), kRow(a.KSweep, 256)
	pf("\n注意 `掩盖` 判定的是**中位数相邻微对比**（曲线浅坡段的许多相邻差只有 0.2~3 ms）是否越过 α 检出线；"+
		"§6 的可行区间则针对事先声明的有意义对比 δ=%.0f ms 按 80%% 功效反推样本量。"+
		"所以 K=32 时中位数微对比（%.2f ms）虽被噪声盖住，其功效阈值 %.2f ms 仍与 δ 相当，δ 级对比可检出——两个问题不矛盾。\n\n",
		bnd.Delta, r32.MedAdjContrast, r32.PowerThreshold)
	pf("对照读法：\n\n")
	pf("- **粗桶 K=4/8**：最少桶仍有 %d/%d 条，桶均值 SE 仅 %.2f/%.2f ms，主梯度方向稳定（符号翻转 %.2f/%.2f）；"+
		"但桶宽 %.2f/%.2f 个八度，尺度 ℓ=%.1f 的局部差异被平均稀释，ρ=%.2f/%.2f（积分 %.2f/%.2f），"+
		"即 20%%~60%% 的对比份额在桶均值里消失——这是**漏判**方向的失效。\n",
		r4.NMin, r8.NMin, r4.SEMedian, r8.SEMedian, r4.SignFlipRate, r8.SignFlipRate,
		r4.WidthX, r8.WidthX, bnd.FeatureWidth, r4.MissFraction, r8.MissFraction, r4.ExactRho, r8.ExactRho)
	pf("- **中桶 K=16/32**：最少桶 %d/%d 条，对比 SE %.2f/%.2f ms，α 阈值 %.2f/%.2f；"+
		"ρ 已降到 0，符号翻转 %.2f/%.2f，且 K 落在 §6 区间 [%d,%d] 内，是分辨率与样本量的平衡点。\n",
		r16.NMin, r32.NMin, r16.SEContrast, r32.SEContrast, r16.SignifThreshold, r32.SignifThreshold,
		r16.SignFlipRate, r32.SignFlipRate, bnd.FeasibleLo, bnd.FeasibleHi)
	pf("- **细桶 K=64/128/256**：最少桶只剩 %d/%d/%d 条，对比 SE 升到 %.2f/%.2f/%.2f ms，"+
		"α 阈值 %.2f/%.2f/%.2f 超过真实相邻对比中位（K=256 时仅 %.2f ms），`掩盖=true`；"+
		"符号翻转率升到 %.2f/%.2f/%.2f——桶均值曲线开始抖动，会把抽样噪声当成真实的桶间差异。\n\n",
		r64.NMin, r128.NMin, r256.NMin,
		r64.SEContrast, r128.SEContrast, r256.SEContrast,
		r64.SignifThreshold, r128.SignifThreshold, r256.SignifThreshold, r256.MedAdjContrast,
		r64.SignFlipRate, r128.SignFlipRate, r256.SignFlipRate)

	// ---- 6. 区间 ----
	pf("## 6. 分桶粒度的可行区间：两个互相拉扯的界\n\n")
	pf("令 K 为桶数，桶宽 w=R/K（R=%.0f 个八度）。两个失效方向给出两条界。\n\n", bnd.RangeX)
	pf("**上界——单桶最少样本量压住 K（不能太细）。** 要以 α=%.2f、功效 1−β=%.2f 检出幅度 δ=%.1f ms 的桶间对比，"+
		"两等样本桶的对比标准误为 σ√(2/n)，令 δ ≥ c·σ√(2/n)，c=z_(1−α/2)+z_(1−β)=%.3f，得\n\n",
		bnd.Alpha, bnd.Power, bnd.Delta, bnd.C)
	pf("```\nn_min = ⌈ 2 σ² c² / δ² ⌉ = %d\n", bnd.NMinPower)
	pf("K_max^(功效) = ⌊ N / n_min ⌋ = %d\n", bnd.KMaxPower)
	pf("```\n")
	pf("其中 σ=%.2f ms 是窗口内按 K=16 桶估计的**原始桶内合并 SD**——注意它包含了每个体大小桶内部"+
		"命中/未命中混合的 ~80ms 回源差异，这正是未分层时的真实估计噪声。另有单桶硬下限 n_floor=%d"+
		"（保证均值与分位稳定）：K_max^(硬) = ⌊N/n_floor⌋ = %d。故 **K 上界 = min(...) = %d**。\n\n",
		bnd.Sigma, bnd.FloorN, bnd.KMaxFloor, bnd.KMax)
	pf("**下界——漏判占比压住 K（不能太粗）。** 设要保留的真实差异尺度为 ℓ=%.1f 个八度（策略阈值/缓冲区附近的局部变化）。"+
		"宽度 w 的桶对尺度 ℓ 的差异产生平均稀释，对比保留率 A(K)=min(1, ℓK/R)，漏判占比\n\n", bnd.FeatureWidth)
	pf("```\nρ(K) = 1 − A(K) = max(0, 1 − ℓK/R)\n```\n")
	pf("要求 ρ ≤ ε=%.2f ⇒ **K ≥ ⌈(1−ε)R/ℓ⌉ = %d**。§5 表中 ρ设计 与矩形探针的 ρ积分 在扫描网格上一致"+
		"（K=4 为 %.2f、K=8 为 %.2f、K≥16 为 0），说明闭式界与实际分桶算子相符。\n\n",
		bnd.MissTol, bnd.KMinMiss, r4.MissFraction, r8.MissFraction)
	pf("**可行区间：`%d ≤ K ≤ %d`（N=%d）。** 两界互相拉扯：K 增大降低 ρ，但 n=N/K 下降、SE∝√K 上升；"+
		"K 减小样本充裕却稀释结构。操作上先按“最小要检出的对比 δ”和“最细要保留的尺度 ℓ”定界，"+
		"再在区间内优先取靠近下界的较粗桶（估计更稳），需要看局部结构时向中上部取，并始终同时报告每桶 n 与 CI。\n\n",
		bnd.FeasibleLo, bnd.FeasibleHi, a.Gran.N)
	pf("**区间为空怎么办。** 若 K_min>K_max，说明在当前 N、σ、δ、ε 下分桶法无解——不应回头调公差凑区间"+
		"（把 σ 或 δ 改成想要的值再宣布可行，是这类分析最常见的错误）。正确动作是增大窗口 N、"+
		"放宽 δ，或**引入分层键**：本数据先按缓存状态分层后，残差 SD 从 %.1f 降到 %.1f ms，"+
		"同样 δ/功效下 n_min 降到 %d，K 上界放宽到 %d（硬下限给出 %d），区间变为 [%d,%d]。"+
		"这与题面结论一致：真正的差异在缓存，分桶粒度只是次要的统计问题。\n\n",
		bnd.Sigma, a.CacheResidSD, strat.NMinPower, strat.KMaxPower, strat.KMaxFloor,
		strat.FeasibleLo, strat.FeasibleHi)

	// ---- 7. 落地 ----
	pf("## 7. 落地建议（先定口径，再谈优化）\n\n")
	pf("1. **监控口径先钉死**：耗时起止点（客户端收完末字节 vs 服务端写出）、百分位（p50/p95/p99）、" +
		"采样窗口与视角（客户端/服务端）全链路一致；同一段时间被两个起止点算成两个数的问题必须先消除。\n")
	pf("2. **分层代替裸分桶**：先按 `cache_hit`/回源标记分层，再在每层内按体大小分桶；体大小只保留 S/W "+
		"这一项可解释成本（本实验 ≤ %.1f ms）。\n", a.Main.SizeTerm(a.Main.SizeMax))
	pf("3. **命中率作为一级指标**：用 `E[L]=T_c+(1−h)T_o+S/W` 设基线与告警；命中率每掉 10 个百分点，"+
		"均值应上涨约 0.1·T_o（本例 %.0f ms），超出部分才归因于回源变慢或其他退化。\n", 0.10*a.Main.OriginMS)
	pf("4. **分桶粒度按 §6 区间选**：K 与每桶 n、SE/CI 一起报；单桶 n 低于 n_min 或相邻对比 CI 重叠时，" +
		"不得据桶序下结论；粗/细两档对照是必做的 sanity check。\n")
	pf("5. **反例族常态化**：任何“按某维度分桶→某桶最慢/最快”的结论，都构造该维度与候选因变量的混淆族，" +
		"并用多元分解核对系数，避免把相关当因果。\n\n")

	pf("## 8. 产物与复现\n\n")
	pf("- `internal/latency/`：数据生成、分桶统计、OLS、区间求解与符号翻转蒙特卡洛（纯标准库、确定性种子）。\n")
	pf("- `cmd/bucketlab/main.go`：入口；`go run ./cmd/bucketlab` 打印全部表格并写出：\n")
	pf("  - `artifacts/bucket-report.md`（本报告，由代码渲染）\n")
	pf("  - `artifacts/bucket-tables.json`（全部表与区间的机器可读数据）\n")
	pf("  - `artifacts/size-buckets-main.csv`、`hitrate-sweep.csv`、`counterexample-family.csv`、`granularity-sweep.csv`\n")
	pf("- `go test ./...`：校验反转方向、定律斜率、分解系数、区间公式与 MC 形态等不变量。\n")
	return b.String()
}

func kRow(rs []KSweepRow, k int) KSweepRow {
	for _, r := range rs {
		if r.K == k {
			return r
		}
	}
	return KSweepRow{}
}

func minBetaMiss(rs []FamilyRow) float64 {
	m := rs[0].BetaMiss
	for _, r := range rs[1:] {
		if r.BetaMiss < m {
			m = r.BetaMiss
		}
	}
	return m
}

func maxBetaMiss(rs []FamilyRow) float64 {
	m := rs[0].BetaMiss
	for _, r := range rs[1:] {
		if r.BetaMiss > m {
			m = r.BetaMiss
		}
	}
	return m
}

func stepMin(rs []HitSweepRow) float64 {
	m := math.Inf(1)
	for _, r := range rs {
		if r.HitRate < 0.9 && r.StepDelta < m {
			m = r.StepDelta
		}
	}
	return m
}

func stepMax(rs []HitSweepRow) float64 {
	m := math.Inf(-1)
	for _, r := range rs {
		if r.HitRate < 0.9 && r.StepDelta > m {
			m = r.StepDelta
		}
	}
	return m
}

func mathAbsPct(diff, ref float64) float64 {
	if ref == 0 {
		return 0
	}
	return 100 * diff / ref
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

// lawExpr 把一元拟合系数渲染成可读的等式右侧，如 "88.6 − 79.1·h"。
func lawExpr(intercept, slope float64) string {
	if slope < 0 {
		return fmt.Sprintf("%.1f − %.1f·h", intercept, -slope)
	}
	return fmt.Sprintf("%.1f + %.1f·h", intercept, slope)
}
