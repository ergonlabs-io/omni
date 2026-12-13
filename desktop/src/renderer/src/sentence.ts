// The daemon's messages start the way an error does, and here they stand alone. omni keeps
// its small letter, as it does everywhere, and so does a file's name or a path, which the
// daemon starts a message with as the file is called: locked.pdf isn't Locked.pdf.
const keeps = (first: string): boolean => first.startsWith('omni') || /[./\\]/.test(first)

export const sentence = (text: string): string => {
  const first = text.split(/\s/, 1)[0] ?? ''
  return keeps(first) ? text : (text[0]?.toUpperCase() ?? '') + text.slice(1)
}
