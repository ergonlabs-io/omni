// What the first screen offers to start from: everyday office work, in a person's words.
// A click only fills in New session's prompt. Nothing is sent until the person chooses
// Create, and they pick the folder there.
//
// Each prompt says what not to touch, so a first task can't change what the person
// didn't mean it to, and asks only for what omni can do: read CSV, PDF and Office files,
// add a sheet to a workbook that exists, edit cells, and move files in the folder.
export type Example = { title: string; prompt: string }

export const EXAMPLES: Example[] = [
  {
    title: 'Reconcile a bank statement',
    prompt:
      'Match the bank statement CSV in this folder against the ledger spreadsheet. List every line that doesn’t match, with its date and amount. Don’t change either file.',
  },
  {
    title: 'Pull invoice totals into a sheet',
    prompt:
      'Read the invoice PDFs in this folder. Add a new sheet to the spreadsheet here with each invoice’s supplier, date, invoice number and total, one row each. Don’t change the existing sheets.',
  },
  {
    title: 'Compare two versions of a contract',
    prompt: 'Compare the two versions of the contract in this folder. List what changed, clause by clause, in plain words. Don’t edit either file.',
  },
  {
    title: 'Tidy up a folder',
    prompt:
      'Suggest clearer names and subfolders for the files in this folder. Show me the plan and wait for my yes before you move anything. Don’t delete anything.',
  },
  {
    title: 'Update a budget spreadsheet',
    prompt: 'In the budget spreadsheet in this folder, add a column for next year at 5% growth. Keep the formulas working. Don’t change anything else, and tell me what you changed.',
  },
]
