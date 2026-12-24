import { useEffect, useState } from 'react'
import type { RatingChange, User } from './protocol'

interface Props {
  user: User
  /** Set when the game is over. */
  change?: RatingChange
  /** Time left when the server last told us, and when that was. */
  ms: number
  receivedAt: number
  running: boolean
}

export function PlayerBar({ user, change, ms, receivedAt, running }: Props) {
  // Only for display: the server owns the clocks and corrects this one with
  // every message.
  const [now, setNow] = useState(receivedAt)
  useEffect(() => {
    if (!running) return
    const timer = setInterval(() => setNow(performance.now()), 100)
    return () => clearInterval(timer)
  }, [running])

  const left = running ? Math.max(0, ms - Math.max(0, now - receivedAt)) : ms
  return (
    <div className="player">
      <span>
        {user.name} {!user.computer && <small>({change ? formatChange(change) : user.rating})</small>}
      </span>
      <span className={running ? 'clock running' : 'clock'}>{formatClock(left)}</span>
    </div>
  )
}

/** "1200 → 1216, +16" */
function formatChange({ before, after }: RatingChange): string {
  const diff = after - before
  return `${before} → ${after}, ${diff < 0 ? '−' : '+'}${Math.abs(diff)}`
}

/** "4:07", or "0:09.3" in the last 20 seconds. */
function formatClock(ms: number): string {
  const tenths = ms < 20_000
  const total = tenths ? Math.floor(ms / 100) / 10 : Math.ceil(ms / 1000)
  const minutes = Math.floor(total / 60)
  const seconds = total - minutes * 60
  return `${minutes}:${tenths ? seconds.toFixed(1).padStart(4, '0') : String(seconds).padStart(2, '0')}`
}
