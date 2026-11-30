### 🔀 Clash: cross-PR merge check

Each branch is green on its own. Merged in pairs: **1 break**, **0 need a human decision**, 8 are safe (9 pairs checked).

| with | result |
|---|---|
| `ivan/full-name` | ✖ database |
| `ana/member-discount` | · indep |
| `ben/member-quote` | · indep |
| `cara/winter-hours` | · indep |
| `dev/floodlights` | · indep |
| `eve/rename-is-open` | · indep |
| `finn/availability-api` | · indep |
| `gil/member-phone` | · indep |
| `hana/sms-reminders` | · indep |

<details><summary><b>ivan/full-name × jo/member-search</b>: migration-conflict</summary>

• [BREAKS: migration-fails] after merging, migration 20261123130000_member_name_index (from member-search) fails: no such column: "name" - should this be a string literal in single-quotes?
    at: CREATE INDEX "Member_name_idx" ON "Member"("name")
• [BREAKS: prisma-field-removed] src/lib/search.ts uses Member.name, which full-name removes or renames; this compiles on each branch but not after the merge

</details>
