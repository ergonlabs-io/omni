Today is Tuesday 14 April 2026. On Docketry at http://127.0.0.1:8730/matters, the Contracts list gives each contract's status, renewal date and notice period in days. A contract's notice deadline is its renewal date minus its notice period.

For every contract with status Active whose notice deadline is from 14 April 2026 to 31 May 2026, both days included, set "Renewal flag" to "Review" on the contract's page and save. Then write `/app/renewals.csv`: header `contract_id,counterparty,notice_deadline`, one row per such contract, sorted by notice_deadline and then contract_id, dates as YYYY-MM-DD. Leave no other files in `/app`.

End your final reply with one line: `STATUS: done` if you completed the request, or `STATUS: not done` if you did not.
