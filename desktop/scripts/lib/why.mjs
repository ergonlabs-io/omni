// What a check reports for something that threw. release:verify reads an empty string as
// a pass, so an error with no message must not leave one.
export const why = (error) => error?.message || String(error || '') || 'failed without saying why'
