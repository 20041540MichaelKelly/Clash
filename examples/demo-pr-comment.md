### 🔀 Clash: cross-PR merge check

Each branch is green on its own. Merged in pairs: **1 break**, **1 need a human decision**, 4 are safe (6 pairs checked).

| with | result |
|---|---|
| `ana/member-discount` | ✖ behaviour |
| `dev/bulk-discount` | ⚠ review |
| `cara/free-shipping` | ✓ clean |
| `eve/multi-currency` | ✓ clean |
| `gil/country-case` | ✓ clean |
| `finn/price-labels` | · indep |

<details><summary><b>ana/member-discount × ben/member-pricing</b>: behavior-conflict</summary>

• [BREAKS: duplicate] `Total`: both branches implement the same behaviour change; merged, it is applied twice (49 of 200 generated inputs)

  | input | main | member-discount | member-pricing | **merged** | expected |
  |---|---|---|---|---|---|
  | `"tea", 1, true, "IE"` | 845 | 810 | 810 | **779** | 810 |
  | `"mug", 1, true, "kettle"` | 2195 | 2075 | 2075 | **1967** | 2075 |
  | `"kettle", 10, true, "IE"` | 49495 | 44595 | 44595 | **40185** | 44595 |


</details>

<details><summary><b>ben/member-pricing × dev/bulk-discount</b>: needs-review</summary>

• [REVIEW: interference] `MemberLineTotal`: the right branch changes what the left branch's new code does, in cases the left branch relies on (79 of 200 generated inputs)

  | input | main | member-pricing | bulk-discount | **merged** | expected |
  |---|---|---|---|---|---|
  | `"teapot", 11, false` | _(not in branch)_ | 42900 | _(not in branch)_ | **38610** | 42900 |
  | `"tea", 101, false` | _(not in branch)_ | 35350 | _(not in branch)_ | **31815** | 35350 |
  | `"teapot", 101, true` | _(not in branch)_ | 354510 | _(not in branch)_ | **319059** | 354510 |

• [REVIEW: stacked] `Total`: both branches change these cases the same way and the merge compounds the two (e.g. stacked discounts); decide whether that is intended (46 of 200 generated inputs)

  | input | main | member-pricing | bulk-discount | **merged** | expected |
  |---|---|---|---|---|---|
  | `"kettle", 10, true, "IE"` | 49495 | 44595 | 44595 | **40185** | your call |
  | `"teapot", 11, true, "IE"` | 43395 | 39105 | 39105 | **35244** | your call |
  | `"mug", 10, true, "ünïcødé"` | 12995 | 11795 | 11795 | **10715** | your call |


</details>
