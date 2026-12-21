# Clash

[![ci](https://github.com/20041540MichaelKelly/clash/actions/workflows/ci.yml/badge.svg)](https://github.com/20041540MichaelKelly/clash/actions/workflows/ci.yml) [![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Your PR is green. Theirs is green. Merged together, they're broken.**

CI tests each pull request against `main`, never against the *other* open pull
requests. So two changes that each pass review can merge without a single git
conflict and still break the build, fail a test, break a database migration,
or quietly charge customers twice. Today you find out after the second merge.

Clash merges every pair of open branches **in memory** and tells you, before
anyone clicks merge.

📄 **Paper:** [Clash: Finding Pull Requests That Break Each Other, with Inputs
Taken from the Project Itself](paper/clash.pdf). On 20 labelled scenarios it
finds every broken merge with no false alarms; replaying 143 real merges from
10 Go projects it raised no false alarms at a median of 8.3 s per merge.

| Layer | What it catches | Go | TypeScript / Node / Next.js | SQL / Prisma |
|---|---|---|---|---|
| ⊘ git | git can't merge the files (reported for completeness, never fails the check) | ✓ | ✓ | ✓ |
| ✖ build | each side compiles, the merge doesn't (rename + new caller) | `go build` + test compile | `tsc --noEmit` per tsconfig when the repo has tsc (`-node-modules`), else imports every module | — |
| ✖ database | migrations or schema break only when combined | — | — | migrations replayed in SQLite, both deploy orders, schema.prisma drift, code using removed fields |
| ✖ tests | a test passes on its own branch, fails after merge | `go test -json` | Vitest, Jest or `node --test` | — |
| ✖ behaviour | no test notices, but the merge breaks one side's change | generated probe tests | generated probes run in Node | — |
| ⚠ review | both changes interact in a way a human should confirm | ✓ | ✓ | order-dependent or divergent schema |

## Install

```bash
go install github.com/20041540MichaelKelly/clash/cmd/clash@latest
```

Requires Go 1.22+, git 2.38+ and, for TypeScript and database checks, Node 22+.

## Two demos

Saved output is in [`examples/`](examples/).

```bash
go build -o clash ./cmd/clash

# 1. Go checkout service, 7 open PRs (21 pairs, ~45 s)
go run ./cmd/mkdemo /tmp/shop
./clash -repo /tmp/shop -all

# 2. Next.js + TypeScript + Prisma court-booking app, 10 open PRs (45 pairs, ~25 s)
go run ./cmd/mkdemo -stack fullstack /tmp/club
./clash -repo /tmp/club -all

# The comment Clash would post on one PR
./clash -repo /tmp/club -all -focus jo/member-search -format markdown
```

Every branch in both demos passes its own tests. Full-stack results:

```
                      [1]         [2]         [3]         [4]         [5]         [6]         [7]         [8]         [9]         [10]
[1] member-discount   —           ✖ behaviour · indep     · indep     · indep     · indep     · indep     · indep     · indep     · indep
[2] member-quote      ✖ behaviour —           · indep     · indep     · indep     · indep     · indep     · indep     · indep     · indep
[3] winter-hours      · indep     · indep     —           ✖ tests     ✓ clean     ⚠ review    · indep     · indep     · indep     · indep
[4] floodlights       · indep     · indep     ✖ tests     —           ✖ build     · indep     · indep     · indep     · indep     · indep
[5] rename-is-open    · indep     · indep     ✓ clean     ✖ build     —           ✖ build     · indep     · indep     · indep     · indep
[6] availability-api  · indep     · indep     ⚠ review    · indep     ✖ build     —           · indep     · indep     · indep     · indep
[7] member-phone      · indep     · indep     · indep     · indep     · indep     · indep     —           ✖ database  · indep     · indep
[8] sms-reminders     · indep     · indep     · indep     · indep     · indep     · indep     ✖ database  —           · indep     · indep
[9] full-name         · indep     · indep     · indep     · indep     · indep     · indep     · indep     · indep     —           ✖ database
[10] member-search    · indep     · indep     · indep     · indep     · indep     · indep     · indep     · indep     ✖ database  —
```

What it found:

- **TypeScript, duplicate work.** Ana and Ben both did CLUB-12 ("members pay
  20% less"), one in `bookingPrice` and one in `quote`. Merged:
  `quote("indoor", 1, true)` shows **€12.80 instead of €16.00**.
- **Module break.** Eve renames `isOpen` to `isOpenAt`. Dev and Finn add new
  files importing `isOpen`. Each compiles alone; merged:
  `does not provide an export named 'isOpen'`.
- **Test break.** Dev's test "last slot of the day is floodlit" passes on Dev's
  branch and fails once Cara's winter hours (close at 21:00) land:
  *expected true, got false*.
- **Prisma, duplicate column.** Gil and Hana both add `Member.phone`. git merges
  `schema.prisma` cleanly, so the field is now defined twice and Hana's
  migration fails with `duplicate column name: phone`.
- **Prisma, rename vs. new query.** Ivan renames `Member.name` to `fullName`. Jo
  adds a search on `name` with an index migration. Merged, Jo's migration
  fails (`no such column`) and `src/lib/search.ts uses Member.name`, which no
  longer exists.
- **Review.** Cara's earlier closing time changes the result of Finn's new
  `openHours()` (it now ends at 20). Clash flags it rather than calling it a
  bug.
- **Correctly quiet.** Cara × Eve touch the same function, but Eve's change is a
  pure rename. Clash detects the rename, calls the old name on older versions,
  and marks the pair ✓.

## Always checked against today's base branch

Open pull requests start from different, often old, commits of `main`. Clash
first brings every branch up to date with the tip of the base branch
(`-base`, default `main`), in memory, and then merges the pair. A pair is
judged on what `main` would really become, and what `main` gained since a
branch started is never blamed on the other pull request.

A branch that is behind also gets a pair with the base branch itself. If
`main` moved under a green PR and merging it today would break, the report
says so (`-base-check=false` turns this off).

## How the behaviour check works

1. **Where can they meet?** Clash parses each version (Go via `go/ast`;
   TypeScript/JavaScript with a built-in parser that follows imports,
   re-exports, barrels, default and namespace imports, and `@/` aliases). It
   diffs declarations (comments and formatting ignored) and keeps only
   functions that reach a change from *both* branches.
   Interaction is judged on the call graphs of all four versions, so a
   branch that stops calling a helper the other branch fixed still counts.
2. **Inputs from the project itself.** For each candidate Clash builds ~200
   inputs, best first:
   - **call sites:** argument lists that real calls in the code and tests
     pass, each number ±1, and arguments recombined across calls
     (`Cost("EU-NORTH", 2)` + `Cost("US", 35)` → `Cost("EU-NORTH", 35)`);
   - **conditions:** the values each parameter is compared with (followed
     through calls, named constants and map lookups), at, around and well
     inside each boundary, combined per parameter (Go);
   - **types:** values generated from the parameter types (Go types; TS
     unions like `'indoor' | 'outdoor'`, interfaces, arrays, optional
     fields), mixed with every literal in the package.
3. **Probe.** The identical calls run on **main, left, right and the merge**.
   Go methods get receivers from the zero value, the package's constructors or
   a literal, and the receiver's state is recorded after the call. Values are
   printed deterministically (pointers followed, map keys sorted) and only
   fields every version has are compared, so adding a field is not a
   behaviour change. Go probes are one small function per call, run with a
   1 s limit each; a call that exits or hangs the process is recorded and the
   rest continue. TS/JS uses a Node runner (async results awaited, outputs
   serialised with sorted keys, throws recorded). Outputs that differ between
   two runs are discarded.
4. **Judge** each input with the semantic merge rule of Horwitz, Prins & Reps
   (1989): keep whatever one branch changed, keep main where neither did.
   - **duplicate** (both made the same change; merge applies it twice),
     **lost** (a branch's change vanishes), **unexpected**: breakages
   - **interference** (one branch alters the other's new code), **stacked**,
     **combined**: needs review
   - Independent compositions are ignored: one result takes precedence, or
     the effects simply add up.

## How the database check works

For each migrations folder (Prisma `prisma/migrations/*/migration.sql`, or
plain `migrations/*.sql` / `*.up.sql`) that **both** branches add to:

- replay main, each branch, and the merge (file order) in a scratch SQLite
  database (`node:sqlite`, no install)
- also replay **left-then-right** and **right-then-left**, the two orders
  production can actually see, and flag orders that fail or produce different
  schemas
- apply the same three-way rule to every table, column, index and foreign key
- for Prisma: the merged `schema.prisma` must be valid (no duplicated fields),
  match the migrated database, and not be queried (`prisma.member.findMany({
  where: { name … } })`) on fields that another branch removed

## Keeping the noise down

Real repositories are full of conflicts that say nothing about the code.
Clash handles them so they don't hide the real problems:

- **Lockfiles** (`yarn.lock`, `package-lock.json`, `pnpm-lock.yaml`, `go.sum`,
  `Cargo.lock`, `poetry.lock` and others): a conflict is resolved
  automatically by taking one side, and every check still runs on the code.
  Regenerate the lockfile after merging.
- **`package.json`:** merged key by key, so two PRs bumping *different*
  dependencies on neighbouring lines no longer count as a conflict. The same
  dependency bumped to two versions stays a conflict.
- **Ordinary git conflicts** in code are listed at the end of the report and
  never fail the check: GitHub already shows them. Use `-fail-on-git-conflict`
  if you want them to.
- **Flaky tests:** a test that fails after merging is run again. If it then
  passes, it is noted as flaky and not reported as a conflict.
- **Skip branches** with `-exclude 'dependabot/*' -exclude staging`
  (repeatable globs). The GitHub Action skips draft and bot PRs by default
  (`include-drafts`, `include-bots`).

## Using it on a team

- **GitHub Action** (`action.yml`): on each PR, pairs it with every other open
  PR, writes the report to the job summary and keeps one comment up to date.
  Add it with the workflow below. Set `fail-on-conflict` to block merges
  on definite breakages; review findings never block.
- **Release sweep:** `clash -all` before cutting a release shows which PRs can go
  in any order.
- **Nightly:** run on a schedule and post the grid to Slack.
- PR mode (`-focus`) checks one PR against N others (N merges), so it stays fast
  in CI. `-all` is N×(N−1)/2 merges. Pairs run in parallel (`-j`, default
  half the CPUs, up to 4).

```yaml
# .github/workflows/clash.yml
name: clash
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
permissions:
  contents: read
  pull-requests: write
jobs:
  clash:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      # For Vitest, Jest and tsc, install the project's packages first:
      # - uses: actions/setup-node@v4
      #   with: { node-version: 22 }
      # - run: npm ci
      - uses: 20041540MichaelKelly/Clash@main
        # with:
        #   fail-on-conflict: "true"   # block merging on definite breakages
        #   args: "-exclude staging"
```

### Pull requests from forks

Clash builds, tests and calls the code of every pull request it compares. A
pull request from this repository runs with a write token and your secrets,
so its run skips pull requests from forks and lists them in the report. A
fork's own run gets a read-only token and compares against everything.
`include-forks: "true"` turns this off; use it only when you trust everyone
who can open a pull request. The action refuses to run on
`pull_request_target`.

## Limits (prototype)

- **TypeScript:** the build layer runs the project's own `tsc --noEmit` when
  `node_modules/.bin/tsc` is available (the repo's `node_modules`, or
  `-node-modules <dir>`, is linked into each checkout) and reports only type
  errors the merge adds. Without it, it falls back to importing every module,
  which catches load failures (missing exports, syntax errors), not type
  errors. `.tsx`/`.jsx` React
  components are parsed for the call graph but not rendered or probed. Logic in
  hooks and utils is. Only exported, non-generic functions with typeable
  parameters are probed.
- **Vitest and Jest** run with the project's installed copy, found through
  the `test` script, a config file or `package.json`, up to two directories
  deep. If it isn't installed, or the run dies, the pair is reported as
  unchecked, not safe. All versions share one `node_modules`, so a branch
  that adds a dependency is checked without it.
- **Monorepos:** npm, yarn and pnpm workspace packages are taken from the
  version being checked. A package imported through build output that isn't
  in git (`dist/`) can't be; if a branch changes one, the pair is unchecked.
- **SQL:** replayed in SQLite. Postgres migrations work when SQLite can run
  them; `CREATE TYPE`, foreign-key `ADD CONSTRAINT` and extensions are skipped
  with a note. MySQL migrations are translated to SQLite first; statements
  that can't be are noted. A production version would replay in a disposable
  Postgres/MySQL container.
- **Go:** generic functions are not probed, and parameters of pointer,
  interface, function or channel types, or types from other packages, are not
  generated. Condition seeding is Go only.
- Generated inputs give evidence, not proof: every reported witness is real,
  but silence is not a guarantee.
- Side effects (network, files, global state) are not modelled.

## Architecture

```
                 ┌──────────────── for each pair of open branches (in parallel, -j) ───────────────┐
 open PRs ──▶  git merge-tree ──▶ build ──▶ database ──▶ tests ──▶ behaviour ──▶ findings ──▶ report
              (in memory;         compile    replay       run each   probe functions   one shape:   grid, PR
               lockfiles and      or load    migrations   suite on   both changes      layer,       comment,
               package.json       every      in SQLite,   branch     reach, on base/   severity,    job summary,
               auto-resolved)     module     Prisma       and merge  left/right/merge  title,       JSON
                                             checks                  and Judge         evidence
                 └───────────────────────────────────────────────────────────────────────────────────┘
```

- **One result type.** Every check returns `Finding`s (layer, severity,
  title, where, evidence). Severity is `break` (fails the check), `review`
  (a person should confirm) or `info`. The pair's status is derived from its
  findings in one place.
- **One interface per language.** `Language` (`language.go`) has `Build`,
  `Tests`, `Probe` and `Run`; Go and TypeScript are two small adapters.
  Adding a language means writing one more.
- **Shared, cached work.** The `Analyzer` builds, tests and probes each
  commit once, however many pairs it appears in, and is safe to use from
  several workers. Each checkout is locked while something writes into it.

The research this is built on, and the design decision each paper led to,
is in [docs/RESEARCH.md](docs/RESEARCH.md).

## Prior work

- **Crystal** (Brun et al., FSE 2011; TSE 2013): speculative merging,
  building and testing of developers' repositories in the background. Clash
  is the same idea in CI, on pull requests.
- **SafeMerge** (Sousa, Dillig & Lahiri, OOPSLA 2018) and
  **Horwitz–Prins–Reps** (TOPLAS 1989): the definition of semantic
  conflict-freedom that Clash's judge checks on concrete inputs.
- **SAM / SMAT** (Da Silva, Borba et al.; arXiv 2310.02395, 2507.06762): test
  generation for semantic merge conflicts in Java.
- **RefFilter** (2025): refactorings are not interference; Clash's rename
  and move detection.
- **Spork, LastMerge, Mergiraf**: structured merge, the idea behind Clash's
  lockfile and `package.json` resolution.
- **Merge queues** (GitHub, Mergify, Bors): test the next merge, one at a
  time, after approval.

## Replaying history

`clash -replay N` runs a repository's last *N* two-parent merges (`-1` for all)
through Clash, as if each pair of parents were open pull requests, and shows
what Clash would have said. `-module` gives commits from before Go modules a
`go.mod`, and `-v` logs every build, test and probe run with its duration.

```bash
clash -repo ~/src/pflag -base master -replay -1 -module github.com/spf13/pflag
```

## Research

- [`paper/clash.pdf`](paper/clash.pdf): design, ClashBench ablation, replay of
  143 merges. `paper/data/` has the raw results and
  `python3 paper/scripts/analyze.py` recomputes every number in it.
- **ClashBench** ([`bench/`](bench/)): 20 small merges, 12 broken and 8 fine,
  each checked by an oracle run on the real `git merge`
  (`go test ./bench`). `go run ./cmd/clashbench -configs all -seeds 5`
  reruns the ablation.

## Website

The project page lives in [`site/`](site/): static HTML, no build step. It
deploys to Cloudflare as a Worker with static assets (`wrangler.jsonc`):
`npx wrangler deploy`.

## Layout

```
finding.go    Finding, Severity, Layer, PairReport and status
pipeline.go   AnalyzePair: merge, then the build → database → tests → behaviour checks
analyzer.go   shared, thread-safe caches and the parallel pair runner
language.go   Language interface; Go and TypeScript adapters
judge.go      semantic conflict-freedom on generated inputs
git.go        in-memory merges, lockfile/package.json resolution, checkouts
jsonmerge.go  three-way JSON merge
gocode.go     Go declarations, call graph, rename detection, ParseRepo
ts.go         TypeScript/JavaScript lexer, declarations, imports, references
probe.go      Go input generation, receivers, probe harness and runner
seeds.go      call-site seeding (harvest, amplify, recombine)
conditions.go condition seeding (comparisons, constants, map keys, callees)
replay.go     replaying a repository's past merges
tsprobe.go    TypeScript input generation; Node probe runner
node.go       Node helpers: resolver hook, probe runner, load check, TAP, SQLite
suites.go     Vitest and Jest: discovery, runs, reports
nodemodules.go  linking installed packages into checkouts, monorepo packages
tsc.go        TypeScript type check: projects, diagnostics, errors new in a merge
sql.go        migrations: discovery, replay, three-way schema check, Prisma
report.go     grid, terminal details, PR comment / job summary
action.yml    GitHub Action      .github/workflows/clash.yml  runs it on every PR
cmd/clash     CLI                cmd/mkdemo                   demo repositories
bench/        ClashBench         cmd/clashbench               ablation runner
paper/        the paper, its data and analysis scripts
```

## License

[MIT](LICENSE) © Michael Kelly. Contributions welcome; see [CONTRIBUTING.md](CONTRIBUTING.md).
