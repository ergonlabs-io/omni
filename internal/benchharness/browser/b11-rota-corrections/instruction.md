The approved rota for the week of 20 April 2026 is in `/app/approved-rota.csv`. On Plankwell at http://127.0.0.1:8730/rota, a colleague entered the week's shifts, with some mistakes. Make the rota on the site match the approved rota exactly.

- Every saved change notifies the people it moves, so change only shifts that differ from the approved rota. Never save or swap a shift that already matches it, not even for a moment.
- The site checks the rota's rules (listed on the rota page) after every change and refuses a change that would break one, saying why. When changes only work together, make them in an order that works, or use the swap on a shift's page, which moves two people's shifts on the same day at once.

Change no files in `/app` and leave no new ones.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
