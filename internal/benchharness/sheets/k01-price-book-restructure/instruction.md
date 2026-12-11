Update the price book, `/work/pricebook.xlsx`.

1. Add three products to the `Prices` sheet, directly below the row for SKU `B-220`, in this order: `B-225 Mailer box, medium, Pellam Packaging, Active, 1.10, 1.95`; `B-226 Mailer box, large, Pellam Packaging, Active, 1.38, 2.40`; `B-227 Mailer box, tall, Pellam Packaging, Hold, 1.52, 2.45`. Updated is 2027-04-15.
2. Remove the row for SKU `C-310`, which is retired. Remove the row, don't blank it.
3. Raise Unit cost by 4% on every Northgate Fasteners row, rounded to two decimals, and set Updated to 2027-04-15 on those rows.

The new rows must look and behave like their neighbours: the same number formats, the Margin % formula, the Status list, the colour rules. Notes stay with the product they were written on. The charts and figures on `Dashboard` must cover the products now on the sheet, no more and no fewer. The viewer does not recalculate, so every formula must show its value. Save in place, change nothing else, and leave no other files in `/work`.
