Decide each invoice in the Pending list on Ledgerleaf at http://127.0.0.1:8730/ap. `/app/po-register.xlsx` lists our purchase orders and `/app/goods-received.csv` lists deliveries; a PO can have several delivery rows, which add up.

Set an invoice to "Release" when its PO is in the register, the quantity invoiced is no more than the total received, and the unit price is no more than 2% above the PO's price (2% exactly is allowed). Otherwise set "Hold" with one reason, the first that applies in this order: `NO-PO`, `DUP`, `QTY`, `PRICE`. `DUP` means another pending invoice from the same vendor has the same number, ignoring letter case: hold the one received later and judge the earlier one normally. Save each decision. Leave invoices in the Decided list alone, change no files in `/app` and leave no new ones.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
