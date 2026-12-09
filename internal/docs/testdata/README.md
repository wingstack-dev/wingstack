# Renderer conformance cases

`renderer-cases.json` contains hand-authored Markdown inputs and expected HTML.
Keep the expected HTML hand-authored when adding or updating a case. The cases
exercise constructs that shipped pages may omit.

The `requires` field selects which cases apply. This renderer supports
`common`, `wrapped`, `reduced`, `reduced-wrapped` and `authority-rejection`;
`full` cases (ordered lists, tables, deeper headings) are skipped.
