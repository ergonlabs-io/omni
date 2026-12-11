Open this fixed revision of the Wikipedia article on Jersey's parishes: https://en.wikipedia.org/w/index.php?title=Parishes_of_Jersey&oldid=1368972376. Use this revision only, not the current article.

Its first table lists the twelve parishes with their population (2021) and area. Make `/app/jersey-parishes.xlsx` with one sheet, `Parishes`:

- Row 1 is the header: `Parish`, `Population 2021`, `Area km2`.
- Rows 2 to 13 are the parishes in the table's order: the parish's English name only (for example `St Helier`, without the Jèrriais name in brackets), the population as a whole number, and the area in square kilometres as a number (not the miles, and not the rank).
- Row 14 is `Total`, with `=SUM(...)` formulas over rows 2 to 13 in columns B and C.

Read only: do not edit the article or sign in. Leave no other files in `/app`.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
