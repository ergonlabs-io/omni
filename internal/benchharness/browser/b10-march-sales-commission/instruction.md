Today is Friday 10 April 2026. On Ferncastle Wholesale at http://127.0.0.1:8730/orders, work out each sales rep's commission for March 2026 and save it on the site's "Commission: March 2026" page.

A rep's commission is 3% of their net March sales, rounded to the cent:

- Count the rep's orders with status Shipped whose ship date is in March 2026. The order date doesn't matter, and an order with any other status doesn't count.
- Add up the counted orders' totals. Where an order was amended, its amended total (on the order's page) replaces its total at order.
- Subtract every credit note dated in March 2026 that is against a counted order. Ignore credit notes dated in any other month, and credit notes against an order that doesn't count.

Enter 0.00 for a rep with no counted orders, and save all five. Change no files in `/app` and leave no new ones.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
