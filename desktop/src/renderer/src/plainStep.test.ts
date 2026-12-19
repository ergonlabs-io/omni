import { describe, expect, it } from 'vitest'
import { plainStep } from './plainStep'

describe('plainStep', () => {
  it('names a document step by its file, not its command', () => {
    expect(plainStep(`cd /Users/v/Documents && omni doc edit 'Tamsin Rook CV.docx' --hash`)).toBe('Editing Tamsin Rook CV.docx')
    expect(plainStep('/Applications/omni.app/Contents/MacOS/omni doc read /Users/v/a/Budget.xlsx')).toBe('Reading Budget.xlsx')
  })
  it('says what a plain command does', () => {
    expect(plainStep('exiftool IMG_1.jpg')).toBe('Reading a photo’s details')
    expect(plainStep('mv a.txt b/')).toBe('Moving files')
  })
  it('leaves a command with more in it, or unknown, as it is', () => {
    expect(plainStep('ls | wc -l')).toBeUndefined()
    expect(plainStep('make build')).toBeUndefined()
    expect(plainStep('')).toBeUndefined()
  })
})
