- **The rebrand gutter has one exemption mechanism and its section check is
  actually tree-wide.** Follow-up to #692, whose review found two defects live
  on `main`. The `hits=` line carried a `grep -v` filter that re-exempted
  `docs/`, `CHANGELOG.md` and `README.md` on top of `scan_tree`'s
  `DISCUSSION_ALLOWLIST`; it filtered nothing (the allowlist already excluded
  those paths) and would have silently re-exempted three paths the day the
  allowlist was narrowed. It is gone — the allowlist is now the single
  declaration, and the non-git fallback's pattern is derived from that same
  array instead of a hand-kept copy. Separately, the section check
  (`sec_hits`) went through that allowlisted scan while three surfaces
  documented it as "tree-wide, prose included": a `uhttpd.<re-brand>` section
  planted in `docs/` passed. It now runs over a new unexempted
  `scan_tree_all`, so prose cannot name the second-`:8090`-writer shape back,
  and a new control in the suite plants the shape in a prose path and a code
  path and requires the literal scan to skip one while the section scan sees
  both. `CONTRIBUTING.md` points at the allowlist array instead of restating
  an exempt-path list that was already wrong (three named, five actual,
  including a test surface), and the released `CHANGELOG.md` entry no longer
  claims a scoping (#684) that predates it.
