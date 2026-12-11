# Product triage, Monday 13 April 2026

Present: Rosalind (product), Idris (engineering), Mae (support)

## Release planning

- PB-104 (search ignores accents): customers in the Larchfield office hit this daily. Decision: raise to P1 and put it in the April release.
- The "Export fails on large files" ticket is the same problem as PB-102, which Idris is already fixing. Decision: close it as a duplicate of PB-102.
- PB-114 (tooltips cut off): Mae says it confuses new users. Decision: raise to P1.
- PB-109 (calendar week): the fix needs the new date library, which lands after the April cut. Decision: move it to the May release.

## Discussed, no decision

- PB-116 (dark mode contrast): Idris wants design to look first. We'll come back to it next week.

## Housekeeping

- PB-118 (legacy CSV importer): nobody has used it since the new importer shipped. Decision: close it, resolution Won't fix.

## Update after the meeting (Rosalind)

Talked to Mae again: PB-114 is cosmetic and has a workaround. Keep PB-114 at P2, not P1.
