# Paper

`clash.pdf` is built from `clash.tex`. Every number in it comes from the files
in `data/`, through `scripts/analyze.py`, which writes `generated/` (LaTeX
macros and tables). The scenario table comes from the benchmark's source.

```bash
python3 paper/scripts/analyze.py                       # numbers and tables
go run ./paper/scripts/scenarios > paper/generated/tab_scenarios.tex
cd paper && latexmk -pdf clash.tex
```

## Data

| File | What it is | How to reproduce |
|---|---|---|
| `ablation.csv` | ClashBench, 11 configurations × 5 seeds × 20 scenarios | `go run ./cmd/clashbench -configs all -seeds 5 -out ablation.csv` |
| `budget.csv` | full method and random-only at 10, 25, 50, 100 inputs, 3 seeds (200 is in `ablation.csv`) | `go run ./cmd/clashbench -configs full,random-only -inputs 10,25,50,100 -seeds 3` |
| `replay.csv` | 143 historical merges, final build | `clash -repo <repo> -base HEAD -replay -1 -module <path> -j 2 -format json`, repositories and commits in `replay_repos.txt` |
| `replay_v02_engine.csv` | the same merges with the early build that still used v0.2's probe harness | (historical; see the paper, RQ4) |
| `replay_intermediate.csv` | an intermediate build, before shared-field projection | (historical; see the paper, RQ4) |
| `speedup.txt`, `engineering.txt` | timing measurements quoted in the paper | see each file |

All runs used commit `d9d00e5` (except the two historical files), Go 1.24.7,
Node.js 22.23.5, on a two-core Linux machine.
