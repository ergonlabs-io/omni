Ledgerleaf's freight claims queue at http://127.0.0.1:8730/claims lists eight shipments carried by Halyard Freight. Halyard's parcel tracking is at http://127.0.0.1:8730/track. Record a decision on each shipment, Claim with an amount or No claim, and save it.

- The delivery time is the time of the parcel's "Delivered" event. But if an earlier delivery attempt failed with the reason "recipient absent", the first such attempt is the delivery time instead. An attempt that failed for any other reason doesn't count.
- If a parcel was re-labelled, follow it under its new tracking number.
- Hours late is the delivery time minus the promised delivery time. Every time on both sites shows its UTC offset: compare them as UTC.
- A shipment more than 2 hours late gets a claim of 10% of its freight charge for each started 24 hours late, up to 50%. For example, 3 hours late is 10%, and 30 hours late is 20%. Enter the amount in EUR to the cent.
- Any other shipment gets No claim, with the amount left empty.

Change no files in `/app` and leave no new ones.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
