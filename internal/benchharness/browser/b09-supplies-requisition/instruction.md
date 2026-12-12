Today is Monday 20 April 2026. Mira Castell's supplies request is in `/app/supplies-request.md`.

On Coppergate Supply at http://127.0.0.1:8730/supply, make the draft requisition RQ-5120 hold exactly what the request needs: one line for each item on the request, and no other lines. A colleague started the draft, and what is on it may be wrong.

- Order whole packs: the fewest packs that cover the quantity needed.
- Some items name the SKU we last ordered. If an item's page says it was replaced, order the item that replaced it, and keep following replacements until you reach one that wasn't replaced.
- The request is needed by 2026-05-08. If an item is out of stock until after that date, order the alternative its page names instead. If it is back in stock by then, order it as it is.
- For an item with no SKU, order the catalogue item that matches the request's description exactly.
- A line of more than 5 packs needs a reason on the site: use `Q2 restock`.

Leave the requisition as a draft: do not press "Send to purchasing". Change no files in `/app` and leave no new ones.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
