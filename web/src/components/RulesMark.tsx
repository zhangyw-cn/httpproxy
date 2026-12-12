import { forwardRef, useId } from 'react'
import { rulesMark } from '../capture'
import type { ConfigValues } from '../types'

interface Props {
  file: ConfigValues | null
  failed: boolean
  writeLocked: boolean
  open: boolean
  onOpen: () => void
}

const RulesMark = forwardRef<HTMLButtonElement, Props>(function RulesMark(
  { file, failed, writeLocked, open, onOpen },
  ref,
) {
  const mark = rulesMark(file, failed)
  const popoverId = useId()
  return (
    <>
      <button
        ref={ref}
        type="button"
        className="btn rules-trigger"
        disabled={writeLocked}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-describedby={popoverId}
        onClick={() => {
          if (file == null) return
          onOpen()
        }}
      >
        <svg
          width="16"
          height="16"
          viewBox="0 0 16 16"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          aria-hidden="true"
        >
          <path d="M2 4h12" />
          <path d="M2 8h12" />
          <path d="M2 12h12" />
          <circle cx="6" cy="4" r="1.6" fill="var(--bg)" />
          <circle cx="11" cy="8" r="1.6" fill="var(--bg)" />
          <circle cx="5" cy="12" r="1.6" fill="var(--bg)" />
        </svg>
        规则
      </button>
      <div id={popoverId} className="rules-pop" role="tooltip">
        {mark.lines.map((line, index) => (
          <div key={index}>{line}</div>
        ))}
      </div>
    </>
  )
})

export default RulesMark
