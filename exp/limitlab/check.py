# 校验实验输出的自洽性：实测值必须与解析式在同一模型下相符。
import json, sys
from math import ceil

a = json.load(open(sys.argv[1] if len(sys.argv) > 1 else 'exp/limitlab/results.json'))
cfg = a['config']
R, lam = cfg['client_rate_per_sec'], cfg['bucket_rate_per_sec']
n1, n2 = cfg['clients']['acme'], cfg['clients']['globex']
M = cfg['bucket_cap']
N = n1 + n2
kmax = lam // R


def distinct(m, n):
    return m * (1 - (1 - 1 / m) ** n) if m else 0.0


def analytic(r):
    if r['dim'] == 'T':
        # 单一键承载全部客户端：份额 λ/(NR)。
        return 100 * max(0.0, 1 - lam / (R * N))
    if r['dim'] == 'T+S':
        return 0.0
    keys = distinct(r['fingerprint_space'], n1) + distinct(r['fingerprint_space'], n2)
    k = N / keys
    return 100 * max(0.0, 1 - lam / (R * k))


# 实测与解析的差距来自：指纹哈希使部分键承载 k=2 而非均值 k≈1.5（T+F200），
# 以及令牌桶瞬时补充让被挤请求略少于长期上限。容差按场景给出。
TOL = {'T': 1.0, 'T+S': 0.5, 'T+F200': 12.0, 'T+F2000': 3.0}
rows, bad = [], []
for r in a['results']:
    if '伪造' in r['scenario']:
        continue
    alg, meas = analytic(r), r['measured_squeeze_pct']
    tol = TOL[r['scenario']]
    ok = abs(alg - meas) <= tol
    rows.append((r['scenario'], alg, meas, tol, ok))
    if not ok:
        bad.append(r['scenario'])

for name, alg, meas, tol, ok in rows:
    print(f'{name:9s} 解析={alg:7.2f}%  实测={meas:7.2f}%  差={abs(alg-meas):5.2f}pp  容差={tol:4.1f}  {"一致" if ok else "偏差!"}')

print('\n桶数下界与组合上限：')
LB = ceil(n1 / kmax) + ceil(n2 / kmax)
print(f'  k_max=floor(λ/R)={kmax:.0f}；N={N} ⇒ LB={LB}；M={M} ⇒ 同时可用组合 ≤ {M // LB}')
# 同一组合下无共享所需的桶数就是 LB；若要求每键 1 客户端，则下界抬到 N。
print(f'  注：LB={LB} 对应每键 ≤{kmax:.0f} 客户端仍不超限；要严格每键 1 客户端，下界为 N={N}')
for m in (200, 2000):
    exp_b = distinct(m, n1) + distinct(m, n2)
    # 每个租户至多出现 m 个指纹键，两租户合计上界 2m；期望值按抽样算。
    bound = 2 * m
    verdict = '低于上限' if bound <= M else '突破上限，表满后新键被拒'
    print(f'  m={m:4d}: 期望桶数={exp_b:6.1f}，上界≤{bound}（{verdict}），无共享下界≥{LB}')
print('\n桶满后的伪造探针：')
f = a.get('forge') or next((r for r in a['results'] if '伪造' in r['scenario']), None)
if f:
    print(f'  请求={f["requests"]} 放行={f["allowed"]} 挤占={f["throttled"]} 桶满拒={f["cap_rejected"]} '
          f'桶数={f["buckets"]} 出现的不同指纹键={f["distinct_keys_attempted"]}')

if bad:
    sys.exit('不一致: ' + ', '.join(bad))
