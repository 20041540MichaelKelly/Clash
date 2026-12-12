#!/usr/bin/env python3
"""Compute every number the paper reports from paper/data, and write them as
LaTeX macros (numbers.tex) and tables (tab_*.tex, fig_*.tex).

    python3 paper/scripts/analyze.py      # from the repository root
"""
import csv, os, statistics as st, collections

HERE = os.path.dirname(os.path.abspath(__file__))
DATA = os.path.join(HERE, '..', 'data')
OUT = os.path.join(HERE, '..', 'generated')
os.makedirs(OUT, exist_ok=True)

def load(name):
    with open(os.path.join(DATA, name)) as f:
        return list(csv.DictReader(f))

macros = {}
def m(name, value):
    macros[name] = value

def fmt(x, nd=1):
    return f"{x:,.{nd}f}" if isinstance(x, float) else f"{x:,}"

# ---------- replay ----------
rep = load('replay.csv')
old = load('replay_v02_engine.csv')
mid = load('replay_intermediate.csv')
m('nMerges', len(rep))
m('nRepos', len({r['repo'] for r in rep}))
status = collections.Counter(r['status'] for r in rep)
m('nGit', status['git-conflict']); m('nIndep', status['independent']); m('nClean', status['clean'])
severe = [r for r in rep if r['status'] not in ('git-conflict', 'independent', 'clean', 'needs-review')]
m('nReview', status['needs-review']); m('nBreak', len(severe))
an = [r for r in rep if r['status'] != 'git-conflict']
m('nAnalysed', len(an))
inter = [r for r in an if int(r['interacting']) > 0]
m('nInteractingMerges', len(inter))
probed = [r for r in an if int(r['probed']) > 0]
m('nProbedMerges', len(probed))
m('nProbedFns', fmt(sum(int(r['probed']) for r in an)))
m('nSkippedFns', fmt(sum(int(r['skipped']) for r in an)))
m('nLimit', sum(1 for r in an if 'probe limit' in r['notes']))
broken = [r for r in an if 'already broken' in r['notes']]
m('nBrokenSomewhere', len(broken))
unprobed = [r for r in inter if int(r['probed']) == 0]
m('nInterNoProbe', len(unprobed))
m('nInterNoProbeBroken', sum(1 for r in unprobed if 'already broken' in r['notes']))
m('nProbeRunFailed', sum(1 for r in probed if 'probe run failed' in r['notes']))
m('nProbeDropped', sum(1 for r in probed if 'did not compile' in r['notes']))
reach = sum(int(r['reachable']) for r in an); intr = sum(int(r['interacting']) for r in an)
m('nReachable', fmt(reach)); m('nInteracting', fmt(intr))
ratios = [int(r['interacting']) / int(r['reachable']) for r in an if int(r['reachable']) > 0]
m('medInterShare', f"{100 * st.median(ratios):.0f}")
m('nRatioMerges', len(ratios))
inputs = sum(int(r['inputs']) for r in an)
m('nInputs', fmt(inputs)); m('nCallsiteInputs', fmt(sum(int(r['callsite_inputs']) for r in an)))
m('nConditionInputs', fmt(sum(int(r['condition_inputs']) for r in an)))
secs = sorted(float(r['seconds']) for r in rep)
m('medSec', f"{st.median(secs):.1f}"); m('pninetySec', f"{secs[int(0.9 * len(secs))]:.1f}"); m('maxSec', f"{secs[-1]:.1f}")
m('totalMin', f"{sum(secs) / 60:.0f}")
m('oldProbedFns', fmt(sum(int(r['probed']) for r in old)))
m('oldProbedMerges', sum(1 for r in old if int(r['probed']) > 0))
m('oldSkippedFns', fmt(sum(int(r['skipped']) for r in old)))
m('probeGain', f"{sum(int(r['probed']) for r in an) / sum(int(r['probed']) for r in old):.1f}")
m('midReview', sum(1 for r in mid if r['status'] == 'needs-review'))

# per-repository table
by = collections.defaultdict(list)
for r in rep:
    by[r['repo']].append(r)
lines = []
for repo in sorted(by, key=lambda k: -len(by[k])):
    rs = by[repo]
    c = collections.Counter(r['status'] for r in rs)
    owner, name = repo.split('_', 1)
    lines.append(f"\\texttt{{{owner}/{name}}} & {len(rs)} & {c['git-conflict']} & {c['independent']} & {c['clean']} & "
                 f"{c['needs-review'] + sum(1 for r in rs if r['status'] not in ('git-conflict','independent','clean','needs-review'))} & "
                 f"{sum(int(r['probed']) for r in rs):,} & {st.median(float(r['seconds']) for r in rs):.1f} \\\\")
lines.append("\\midrule")
lines.append(f"Total & {len(rep)} & {status['git-conflict']} & {status['independent']} & {status['clean']} & "
             f"{status['needs-review'] + len(severe)} & {sum(int(r['probed']) for r in rep):,} & {st.median(secs):.1f} \\\\")
open(os.path.join(OUT, 'tab_replay.tex'), 'w').write("\n".join(lines) + "\n")

# ---------- ClashBench ablation ----------
abl = load('ablation.csv')
scen = []
for r in abl:
    if r['scenario'] not in scen:
        scen.append(r['scenario'])
positive = {r['scenario']: r['conflict'] == 'true' for r in abl}
m('nScenarios', len(scen)); m('nPos', sum(positive.values())); m('nNeg', len(scen) - sum(positive.values()))
seeds = sorted({int(r['seed']) for r in abl}); m('nSeeds', len(seeds))
m('nAblationRuns', fmt(len(abl)))
m('nFullRuns', sum(1 for r in abl if r['config'] == 'full'))
cfgs = ['full', 'no-callsites', 'no-conditions', 'no-literals', 'random-only', 'no-methods', 'merge-graph',
        'no-renames', 'no-compfilter', 'no-shapeproj', 'no-prefilter']
label = {'full': 'Full method', 'no-callsites': '$-$ call-site seeding', 'no-conditions': '$-$ condition seeding',
         'no-literals': '$-$ literal seeding', 'random-only': 'random inputs only', 'no-methods': '$-$ method probing',
         'merge-graph': '$-$ four-graph interaction', 'no-renames': '$-$ rename detection',
         'no-compfilter': '$-$ composition filter', 'no-shapeproj': '$-$ shared-field projection',
         'no-prefilter': 'no interaction filter'}
lines = []
summary = {}
for c in cfgs:
    rs = [r for r in abl if r['config'] == c]
    tp = sum(1 for r in rs if r['conflict'] == 'true' and r['correct'] == 'true')
    fn = sum(1 for r in rs if r['conflict'] == 'true' and r['correct'] != 'true')
    fp = sum(1 for r in rs if r['conflict'] == 'false' and r['flagged'] == 'true')
    tn = sum(1 for r in rs if r['conflict'] == 'false' and r['flagged'] != 'true')
    missed = sorted({r['scenario'] for r in rs if r['conflict'] == 'true' and r['correct'] != 'true'})
    falsely = sorted({r['scenario'] for r in rs if r['conflict'] == 'false' and r['flagged'] == 'true'})
    secs_c = st.mean(float(r['seconds']) for r in rs)
    probed_c = sum(int(r['probed']) for r in rs) / len(seeds)
    summary[c] = (tp, fn, fp, tn, secs_c)
    names = ", ".join(f"\\textsf{{{s}}}" for s in missed + falsely) or "--"
    lines.append(f"{label[c]} & {tp}/{tp + fn} & {fp}/{fp + tn} & {secs_c:.2f} & {probed_c:.0f} & {names} \\\\")
    if c == 'full':
        lines.append("\\midrule")
open(os.path.join(OUT, 'tab_ablation.tex'), 'w').write("\n".join(lines) + "\n")
tp, fn, fp, tn, s = summary['full']
m('fullTP', tp); m('fullPos', tp + fn); m('fullFP', fp); m('fullNeg', fp + tn); m('fullSec', f"{s:.2f}")
tp, fn, fp, tn, s = summary['random-only']
m('randTP', tp); m('randRecall', f"{100 * tp / (tp + fn):.0f}")
m('prefilterSec', f"{summary['no-prefilter'][4]:.2f}")
m('prefilterSlowdown', f"{100 * (summary['no-prefilter'][4] / summary['full'][4] - 1):.0f}")
# seed dependence
var = [s for s in scen for c in cfgs
       if 0 < sum(r['correct'] == 'true' for r in abl if r['config'] == c and r['scenario'] == s) < len(seeds)]
m('nSeedDependent', len(var))

# per-scenario matrix (appendix)
lines = []
short = ['full', 'no-callsites', 'no-conditions', 'no-literals', 'random-only', 'no-methods', 'merge-graph',
         'no-renames', 'no-compfilter', 'no-shapeproj', 'no-prefilter']
for s in scen:
    cells = []
    for c in short:
        ok = sum(r['correct'] == 'true' for r in abl if r['config'] == c and r['scenario'] == s)
        cells.append("\\ok" if ok == len(seeds) else ("\\no" if ok == 0 else f"{ok}/{len(seeds)}"))
    lines.append(f"\\textsf{{{s}}} & {'Y' if positive[s] else 'N'} & " + " & ".join(cells) + " \\\\")
open(os.path.join(OUT, 'tab_matrix.tex'), 'w').write("\n".join(lines) + "\n")

# ---------- input budget ----------
bud = load('budget.csv') + [r for r in abl if r['config'] in ('full', 'random-only') and int(r['seed']) <= 3]
budgets = sorted({int(r['inputs']) for r in bud})
m('budgetSeeds', len({int(r['seed']) for r in load('budget.csv')}))
pts = {}
for c in ('full', 'random-only'):
    pts[c] = []
    for b in budgets:
        rs = [r for r in bud if r['config'] == c and int(r['inputs']) == b and int(r['seed']) <= 3]
        tp = sum(1 for r in rs if r['conflict'] == 'true' and r['correct'] == 'true')
        pos = sum(1 for r in rs if r['conflict'] == 'true')
        fp = sum(1 for r in rs if r['conflict'] == 'false' and r['flagged'] == 'true')
        pts[c].append((b, 100 * tp / pos, fp, st.mean(float(r['seconds']) for r in rs)))
first_full = next(b for b, rec, _, _ in pts['full'] if rec == 100)
m('budgetFullAt', first_full)
m('budgetLowRecall', f"{pts['full'][0][1]:.0f}")
m('budgetRandom', f"{pts['random-only'][-1][1]:.0f}")
m('budgetFP', sum(p[2] for c in pts for p in pts[c]))
m('budgetSecLow', f"{pts['full'][0][3]:.2f}"); m('budgetSecHigh', f"{pts['full'][-1][3]:.2f}")
with open(os.path.join(OUT, 'fig_budget.tex'), 'w') as f:
    for c, style in (('full', 'clashA'), ('random-only', 'clashB')):
        coords = " ".join(f"({b},{rec:.1f})" for b, rec, _, _ in pts[c])
        f.write(f"\\addplot[{style}] coordinates {{{coords}}};\n")

with open(os.path.join(OUT, 'numbers.tex'), 'w') as f:
    f.write("% Generated by paper/scripts/analyze.py from paper/data. Do not edit.\n")
    for k, v in macros.items():
        f.write(f"\\newcommand{{\\{k}}}{{{v}}}\n")
for k, v in macros.items():
    print(f"{k:22} {v}")
