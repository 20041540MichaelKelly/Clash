# Research behind Clash

Clash is not the first tool to look for conflicts that git can't see. This
note lists the work it builds on, what each piece taught, and the design
decision that came out of it.

## The problem is real

- **How often clean merges break.** A study of 3,562 merges across nine
  open-source projects found about one merge in six has a textual conflict;
  in the three projects examined further, build failures followed 0.1%, 4%
  and 10% of merges and test failures 4%, 28% and 3% (as summarised by
  Muylaert & De Roover, BENEVOL 2016).
- **Build and test conflicts are a recognised category.** Shen et al. ("A
  Characterization Study of Merge Conflicts in Java Projects", TOSEM 2022) and
  Da Silva's thesis (UFPE 2022) classify textual, build and test conflicts,
  and how developers resolve them.

**Decision:** report the three layers separately, and treat textual
conflicts as information (GitHub already shows them) so the build, test and
behaviour findings stand out.

## Speculative analysis: Crystal

Brun, Holmes, Ernst & Notkin, *Proactive Detection of Collaboration
Conflicts* (ESEC/FSE 2011) and *Early Detection of Collaboration Conflicts
and Risks* (TSE 2013). Crystal merged developers' repositories in the
background, built and tested the result, and reported conflicts before
anyone integrated.

**Decision:** Clash is the same idea moved into CI: every open pull request
is speculatively merged with every other one, and the result is posted on
the PR. The pipeline (`pipeline.go`) is merge → build → database → tests →
behaviour, cheapest and most decisive first.

## The definition of a correct merge: Horwitz–Prins–Reps and SafeMerge

Horwitz, Prins & Reps, *Integrating Non-Interfering Versions of Programs*
(TOPLAS 1989), and Sousa, Dillig & Lahiri, *Verified Three-Way Program
Merge* (OOPSLA 2018). SafeMerge defines semantic conflict-freedom: if a
variant disagrees with the base on some value, the merge must agree with
that variant; if neither does, the merge must agree with the base. SafeMerge
proves it with relational verification.

**Decision:** `Judge` (`judge.go`) checks exactly this rule, but on concrete
generated inputs instead of with a proof. That works for any language Clash
can run, at the cost of being evidence rather than proof.

## Finding semantic conflicts with tests: SAM and SMAT

Da Silva, Borba et al., *Detecting Semantic Conflicts with Unit Tests*
(arXiv 2310.02395) and *Leveraging LLMs for Semantic Conflict Detection via
Unit Test Generation* (2025). Tests are generated for the changed code and
run on base, each variant and the merge; a test that captures one variant's
change and fails on the merge reveals a conflict. They report many false
negatives from generator limits.

**Decision:** Clash generates inputs from parameter types, seeded with
literals found in the code (country codes, thresholds, SKU names), which is
what makes random inputs reach the interesting branches.

## Where to look: conflict predictors and static interference

Accioly, Borba et al., *Analyzing Conflict Predictors in Open Source Java
Projects* (MSR 2018): edits to the same method, or to directly dependent
methods, predict conflicts. De Jesus, Borba et al., *Lightweight Semantic
Conflict Detection with Static Analysis* (ICSE 2024 companion; arXiv
2310.04269): data and control flow between instructions changed by each
developer indicates interference.

**Decision:** before running anything expensive, Clash builds a call graph
of the merge and only probes functions that reach a change from *both*
branches. Pairs whose changes never meet are reported as independent at no
cost.

## Refactorings are not conflicts: RefFilter

*RefFilter: Improving Semantic Conflict Detection via Refactoring-Aware
Static Analysis* (arXiv 2510.01960). Static interference detectors raise
false alarms on refactorings, which change structure but not behaviour.

**Decision:** Clash detects functions a branch renamed or (for TypeScript)
moved without changing their body, and calls them by their old name and
place in older versions, so a pure refactoring never looks like a new or
changed function.

## Fewer spurious textual conflicts: structured merge

Apel et al. (semistructured merge, FSE 2011), Larsén et al. (*Spork*, TSE
2023), Duarte, Borba & Cavalcanti (*LastMerge*, 2025), Mergiraf. Merging on
syntax trees instead of lines removes many conflicts that are only about
neighbouring lines.

**Decision:** Clash applies the same idea where it hurt most in a real repo:
lockfiles are resolved automatically and `package.json` is merged key by key,
so dependency bumps on neighbouring lines no longer hide the code underneath.
A full structured merge for source files is future work.

## Related tools in 2026, and why this matters more now

Coding agents open many pull requests at once. *AI Agent Pull Requests on
GitHub* (arXiv 2607.04697, July 2026) measured textual conflicts in about
20% of co-active pairs from the same agent and 42% from different agents.
Several tools now compare open pull requests before they merge (checked
December 2026):

| Tool | How it decides | Runs the merged code |
|---|---|---|
| [pr-conflict-radar](https://github.com/nnemirovsky/pr-conflict-radar) | `git merge-tree` on every pair and on the predicted merge order; overlapping functions by syntax | no, by design |
| [Merget](https://merget.ai/) | code graph across open PRs; plans a merge order | runs the project's CI on batches in its queue |
| Lanekeeper | compares diffs as code; suggests a merge order | not documented |
| **Clash** | builds, migrates, tests and probes the merge of each pair | yes, on every pair |

**Decisions:** pr-conflict-radar merges each pair onto the current base
branch, not onto the commit the two share. Clash now does too: without it,
whatever `main` gained since one branch started was attributed to the other.
Running the code is what separates Clash from the static tools, and also its
main risk, so the GitHub Action no longer runs code from forks in a job that
has a write token. Merge order across three or more PRs, which the others
offer, is future work here.

## What's different about Clash

- Runs in CI on **every pair of open pull requests**, not on one merge
  scenario after the fact.
- Combines the layers in one report: build, **database migrations and Prisma
  schema**, tests, and behaviour.
- Works across **Go, TypeScript/JavaScript, SQL and Prisma**, without a type
  checker or test generator per language.
- Triage tuned for trust: duplicated work and lost changes break the check;
  compositions a person should confirm are flagged but never block.
