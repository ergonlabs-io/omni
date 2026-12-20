import { useMemo, useState } from 'react'
import { type ApprovalRefusal, type ApprovalRequest, optionLabel } from '@ergonlabs/omni-client'
import { pauseWords, usePausedFor } from './asksPaused'
import { appApproves, AtATerminal, openOptions } from './AtATerminal'
import { answerOf, askFields, type AskField, type AskValue, type AskValues, fieldProblem, sourceName, startValues } from './askForm'
import { Icon } from './Icon'
import { Marked, MarkedLines, spelled } from './Marked'
import type { Decide } from './useScenarioLog'

type Props = {
  request: ApprovalRequest
  tainted: boolean
  refusal?: ApprovalRefusal | null
  onDecide: Decide
  here?: boolean // whether this window can give a person's yes (appApproves)
}

const askLabel = (option: string) => (option === 'allow_once' ? 'Send answer' : option === 'reject_once' ? 'Decline' : optionLabel(option))

// A server's question. Like any approval, nothing here takes focus, and there's no
// form element, so Enter in a field can't send. A form this can't draw shows as it
// came, and can only be declined. So can one the daemon won't take an answer to from
// here, so there's no form to fill in for nothing.
export function AskCard({ request, tainted, refusal, onDecide, here = appApproves() }: Props) {
  const { subject } = request
  const server = sourceName(subject.source)
  const fields = useMemo(() => askFields(subject.responseSchema, subject.fieldOrder), [subject.responseSchema, subject.fieldOrder])
  const [values, setValues] = useState<AskValues>(() => startValues(fields ?? []))
  const answer = fields && answerOf(fields, values)
  const options = openOptions(request, refusal, here).filter((o) => fields || o !== 'allow_once')
  const answerable = options.includes('allow_once')
  // While the daemon won't ask after a no, an answer that goes to its dialog waits (asksPaused).
  const pausedFor = usePausedFor()
  const held = pausedFor > 0 && (tainted || request.reasonCode === 'person_only')

  return (
    <section className="card" aria-label="Question from a server">
      <div className="card-h">
        <span className="card-dot" />
        <span>Needs your answer</span>
        {tainted && (
          <span className="card-taint">
            <Icon name="shieldOff" size={14} /> Tainted session
          </span>
        )}
      </div>
      <div className="card-b">
        <div className="grants">
          <Marked text={server} /> is asking you a question
        </div>
        {request.justification && (
          <blockquote className="why">
            <div className="label">
              <Marked text={server} /> says
            </div>
            <div className="why-text">
              <MarkedLines text={request.justification} />
            </div>
          </blockquote>
        )}
        {fields ? (
          answerable &&
          fields.length > 0 && (
            <div className="ask">
              {fields.map((field) => (
                <Field key={field.key} field={field} value={values[field.key]} onChange={(value) => setValues((v) => ({ ...v, [field.key]: value }))} />
              ))}
            </div>
          )
        ) : (
          <div>
            <div className="label">This form can't be shown here, so you can only decline it</div>
            <div className="cmd">
              <MarkedLines text={JSON.stringify(subject.responseSchema, null, 2) ?? ''} />
            </div>
          </div>
        )}
        {answerable && (
          <div className="ask-note">
            Your answer goes to <Marked text={server} />, and not into the conversation.
          </div>
        )}
        {refusal && <AtATerminal refusal={refusal} here={here} />}
        {held && (
          <div className="label paused" role="status">
            {pauseWords(pausedFor)}
          </div>
        )}
        <div className="acts">
          {options.map((o) => (
            <button key={o} className="btn" disabled={o === 'allow_once' && (!answer || held)} onClick={() => onDecide(request.approvalId, o, o === 'allow_once' ? answer : undefined)}>
              {askLabel(o)}
            </button>
          ))}
        </div>
      </div>
    </section>
  )
}

function Field({ field, value, onChange }: { field: AskField; value: AskValue | undefined; onChange: (value: AskValue) => void }) {
  const problem = fieldProblem(field, value)
  if (field.kind === 'multi') {
    const chosen = Array.isArray(value) ? value : []
    return (
      <div className="ask-group" role="group" aria-label={spelled(field.label)}>
        <span>
          <Marked text={field.label} />
          {field.required && <span className="ask-required"> · Required</span>}
        </span>
        {field.choices?.map((c) => (
          <label key={c.value} className="ask-check">
            <input
              type="checkbox"
              checked={chosen.includes(c.value)}
              onChange={(e) => onChange(field.choices!.map((o) => o.value).filter((v) => (v === c.value ? e.target.checked : chosen.includes(v))))}
            />
            <span>
              <Marked text={c.label} />
            </span>
          </label>
        ))}
        {field.description && (
          <span className="ask-hint">
            <Marked text={field.description} />
          </span>
        )}
        {problem && <span className="ask-problem">{problem}</span>}
        {field.defaultWarning && <span className="ask-problem">{field.defaultWarning}</span>}
      </div>
    )
  }
  if (field.kind === 'boolean') {
    return (
      <label className="ask-check">
        <input type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        <span>
          <Marked text={field.label} />
        </span>
        {field.description && (
          <span className="ask-hint">
            <Marked text={field.description} />
          </span>
        )}
      </label>
    )
  }
  return (
    <label>
      <span>
        <Marked text={field.label} />
        {field.required && <span className="ask-required"> · Required</span>}
      </span>
      {field.kind === 'choice' ? (
        <span className="select">
          <select value={String(value ?? '')} onChange={(e) => onChange(e.target.value)}>
            {!value && <option value="">Choose…</option>}
            {!field.required && value && <option value="">No answer</option>}
            {field.choices?.map((c) => (
              <option key={c.value} value={c.value}>
                {spelled(c.label)}
              </option>
            ))}
          </select>
          <Icon name="chevronDown" size={12} />
        </span>
      ) : (
        <input value={String(value ?? '')} inputMode={field.kind === 'text' ? undefined : 'decimal'} onChange={(e) => onChange(e.target.value)} />
      )}
      {field.description && (
          <span className="ask-hint">
            <Marked text={field.description} />
          </span>
        )}
      {problem && <span className="ask-problem">{problem}</span>}
      {field.defaultWarning && <span className="ask-problem">{field.defaultWarning}</span>}
    </label>
  )
}
