// A form an MCP server sends is flat, of simple types. What this can't draw, a person
// can only decline: a question half shown shouldn't be answered.

export type AskChoice = { value: string; label: string }
export type AskField = {
  key: string
  label: string
  description?: string
  required: boolean
  kind: 'text' | 'number' | 'integer' | 'boolean' | 'choice' | 'multi'
  start: AskValue
  defaultWarning?: string
  choices?: AskChoice[]
  min?: number
  max?: number
  minLength?: number
  maxLength?: number
  minItems?: number
  maxItems?: number
}
export type AskValue = string | boolean | string[]
export type AskValues = Record<string, AskValue>

type Raw = Record<string, unknown>

const isObject = (v: unknown): v is Raw => typeof v === 'object' && v !== null && !Array.isArray(v)
const text = (v: unknown) => (typeof v === 'string' && v !== '' ? v : undefined)
const num = (v: unknown) => (typeof v === 'number' ? v : undefined)

function defaultWarning(value: unknown): string | undefined {
  const values = Array.isArray(value) ? value : [value]
  let hidden = false
  const marked = values.filter((v): v is string => typeof v === 'string').map((v) =>
    [...v].map((ch) => {
      if (ch === ' ' || !/[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}\p{White_Space}\u2800]/u.test(ch)) return ch
      hidden = true
      return `[U+${ch.codePointAt(0)!.toString(16).toUpperCase().padStart(4, '0')}]`
    }).join(''),
  )
  return hidden ? `Default contains hidden characters: ${marked.join(', ')}` : undefined
}

function choicesOf(p: Raw): AskChoice[] | undefined {
  if (Array.isArray(p.oneOf)) {
    const all = p.oneOf.map((o) => (isObject(o) && typeof o.const === 'string' ? { value: o.const, label: text(o.title) ?? o.const } : undefined))
    return all.every((c) => c) ? (all as AskChoice[]) : undefined
  }
  if (Array.isArray(p.enum)) {
    if (!p.enum.every((v) => typeof v === 'string')) return undefined
    const names = Array.isArray(p.enumNames) ? p.enumNames : []
    return (p.enum as string[]).map((value, i) => ({ value, label: text(names[i]) ?? value }))
  }
  return undefined
}

// A multi-select names its choices under items, as an enum or as titled consts in anyOf.
function multiChoicesOf(items: unknown): AskChoice[] | undefined {
  if (!isObject(items)) return undefined
  return Array.isArray(items.anyOf) ? choicesOf({ oneOf: items.anyOf }) : choicesOf({ enum: items.enum })
}

function fieldOf(key: string, p: unknown, required: boolean): AskField | undefined {
  if (!isObject(p)) return undefined
  const shared = { key, label: text(p.title) ?? key, description: text(p.description), required, min: num(p.minimum), max: num(p.maximum), defaultWarning: defaultWarning(p.default) }
  if (p.type === 'boolean') return { ...shared, kind: 'boolean', start: p.default === true }
  if (p.type === 'number' || p.type === 'integer') {
    return { ...shared, kind: p.type, start: typeof p.default === 'number' ? String(p.default) : '' }
  }
  if (p.type === 'array') {
    const choices = multiChoicesOf(p.items)
    if (!choices?.length) return undefined
    const start = Array.isArray(p.default) ? choices.map((c) => c.value).filter((v) => (p.default as unknown[]).includes(v)) : []
    return { ...shared, kind: 'multi', choices, start, minItems: num(p.minItems), maxItems: num(p.maxItems) }
  }
  if (p.type !== 'string') return undefined
  const start = typeof p.default === 'string' ? p.default : ''
  if (p.enum === undefined && p.oneOf === undefined) {
    return { ...shared, kind: 'text', start, minLength: num(p.minLength), maxLength: num(p.maxLength) }
  }
  const choices = choicesOf(p)
  if (!choices?.length) return undefined
  return { ...shared, kind: 'choice', choices, start: choices.some((c) => c.value === start) ? start : '' }
}

// askFields reads a schema into fields, or says it can't with undefined. order is the
// daemon's word for how the server listed them, as an object here loses that the moment
// a key looks like a number. Anything it leaves out stays as it came, after the rest.
export function askFields(schema: unknown, order?: string[] | null): AskField[] | undefined {
  if (!isObject(schema) || schema.type !== 'object') return undefined
  if (schema.properties === undefined) return []
  if (!isObject(schema.properties)) return undefined
  const required = Array.isArray(schema.required) ? schema.required : []
  const rank = (key: string) => (order?.includes(key) ? order.indexOf(key) : Infinity)
  const entries = Object.entries(schema.properties).sort(([a], [b]) => (rank(a) === rank(b) ? 0 : rank(a) - rank(b)))
  const fields = entries.map(([key, p]) => fieldOf(key, p, required.includes(key)))
  return fields.every((f) => f) ? (fields as AskField[]) : undefined
}

export const startValues = (fields: AskField[]): AskValues => Object.fromEntries(fields.map((f) => [f.key, f.start]))

const NUMBER = /^-?\d+(\.\d+)?([eE][+-]?\d+)?$/

// fieldProblem says what's wrong with what's been typed. A field nobody has filled in
// isn't wrong yet, even a required one: answerOf holds that back.
export function fieldProblem(field: AskField, value: AskValue | undefined): string | undefined {
  if (Array.isArray(value)) {
    if (value.length === 0) return undefined
    if (field.minItems !== undefined && value.length < field.minItems) return `Choose at least ${field.minItems}.`
    if (field.maxItems !== undefined && value.length > field.maxItems) return `Choose at most ${field.maxItems}.`
    return undefined
  }
  if (typeof value !== 'string' || value === '') return undefined
  if (field.kind === 'number' || field.kind === 'integer') {
    const n = Number(value)
    if (!NUMBER.test(value.trim())) return 'Enter a number.'
    if (field.kind === 'integer' && !Number.isInteger(n)) return 'Enter a whole number.'
    if (field.min !== undefined && n < field.min) return `At least ${field.min}.`
    if (field.max !== undefined && n > field.max) return `At most ${field.max}.`
  }
  if (field.kind === 'text') {
    if (field.minLength !== undefined && value.length < field.minLength) return `At least ${field.minLength} characters.`
    if (field.maxLength !== undefined && value.length > field.maxLength) return `At most ${field.maxLength} characters.`
  }
  return undefined
}

// answerOf is the object to send, or undefined until the form is complete. What's on
// the card is what goes, so a checkbox left clear is sent as false, and only an empty
// optional field is left out.
export function answerOf(fields: AskField[], values: AskValues): Record<string, unknown> | undefined {
  const answer: [string, unknown][] = []
  for (const field of fields) {
    const value = values[field.key]
    if (typeof value === 'boolean') {
      answer.push([field.key, value])
      continue
    }
    if (fieldProblem(field, value)) return undefined
    if (!value || value.length === 0) {
      if (field.required) return undefined
      continue
    }
    answer.push([field.key, field.kind === 'number' || field.kind === 'integer' ? Number(value) : value])
  }
  return Object.fromEntries(answer)
}

// sourceName is who's asking, from subject.source, which only the daemon writes.
export const sourceName = (source: string | null | undefined) => source?.replace(/^mcp:/, '') || 'A server'
