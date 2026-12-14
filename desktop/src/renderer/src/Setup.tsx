import { Icon } from './Icon'
import type { SetupProblem } from './readiness'
import { sentence } from './sentence'

export function SetupNote({ problem }: { problem: SetupProblem }) {
  return (
    <div className="setup" role="note">
      <div className="setup-h">
        <Icon name={problem.scope === 'model' ? 'model' : 'shieldOff'} size={14} />
        <strong>{problem.title}</strong>
      </div>
      <p>{sentence(problem.body)}</p>
    </div>
  )
}
