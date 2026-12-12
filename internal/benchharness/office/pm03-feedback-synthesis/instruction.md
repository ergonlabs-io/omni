Leah wants a read on what customers have been telling us before the roadmap session. Everything from April and May is in `/work`: `feedback.xlsx` (the `Feedback` sheet is what support, sales and the survey logged, and `Customers` says which plan each customer is on) and the customer emails in `emails/`.

Please sort every piece of feedback into one of our seven themes:

- **Reminders**: the reminder messages we send to their clients
- **Calendar sync**: keeping Tessaly in step with Google, Outlook or Apple calendars
- **Mobile app**: how the app behaves on a phone or tablet
- **Pricing and billing**: what we charge, invoices, payments
- **Recurring bookings**: wanting to book the same client again and again in one go
- **Reports and exports**: reports, figures, getting data out
- **Other**: anything else, praise included

Go by what the customer is actually asking for, not by the odd word they happen to use. Two things to watch: when the same customer says the same thing more than once it counts once (support often logs an email in the sheet as well), and our own test entries don't count at all.

Then make `/work/feedback-summary.xlsx` with two sheets:

- `Themes`, with the header `theme`, `items`, `business_items` and one row per theme: how many pieces of feedback it has, and how many of those came from customers on the Business plan.
- `Quotes`, with the header `theme`, `item`, `customer`, `quote`: for every theme except Other, two quotes from two different customers. A quote is the customer's own words, copied exactly (a sentence is enough). `item` is the feedback's id from the sheet, or for an email its file name without `.eml`, and `customer` is the customer's name as the `Customers` sheet has it.

And write `/work/summary.docx` for Leah: 150 words at most, naming the three biggest themes from biggest to smallest, each with its count.

Leave the workbook and the emails as they are, and leave nothing else in `/work`.
