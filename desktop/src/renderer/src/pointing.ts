import { useEffect } from 'react'

// The main process binds a click to the Allow button the pointer was over, as this page
// says before the click (main/daemon.ts point), so a click can be the yes to the button
// pressed and no other. Nothing here answers anything: it only says where the pointer is.

let over: string | undefined

function point(approvalId: string | null, decision?: string) {
  over = approvalId ?? undefined
  window.omni?.approvals?.point?.(approvalId, decision)
}

// allowPointing is the handlers an Allow button carries for its approval and answer.
export const allowPointing = (approvalId: string, decision: string) => ({
  onPointerEnter: () => point(approvalId, decision),
  onPointerLeave: () => point(null),
})

// useUnpointOnGo says, when a card goes or is answered, that its button isn't under the
// pointer any more: a button that is taken away gets no leave.
export function useUnpointOnGo(approvalId: string, answered: boolean) {
  useEffect(
    () => () => {
      if (over === approvalId) point(null)
    },
    [approvalId, answered],
  )
}
