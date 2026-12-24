import { useState } from 'react'
import { Board } from './Board'
import { PlayerBar } from './PlayerBar'
import type { Color, Level } from './protocol'
import { gameLink, useChess, type ChessState } from './useChess'

const LEVELS: [Level, string][] = [
  ['easy', 'Easy'],
  ['medium', 'Medium'],
  ['hard', 'Hard'],
]

function App() {
  const { state, findGame, cancelFind, createGame, playComputer, move, resign } = useChess()
  const { connected, user, searching, waitingFor, match, position, result, pendingMove, notice } = state
  const idle = connected && !searching && !waitingFor && (!match || result)

  return (
    <main className="app">
      <h1>Chess</h1>
      <p className="status" role="status">
        {statusText(state)}
      </p>
      {notice && (
        <p className="notice" role="alert">
          {notice}
        </p>
      )}

      {match && position && user && (
        <section className="game">
          <PlayerBar
            user={match.opponent}
            change={result?.ratings?.[other(match.color)]}
            ms={position[`${other(match.color)}_ms`]}
            receivedAt={position.receivedAt}
            running={!result && position.turn !== match.color}
          />
          <Board
            position={position}
            color={match.color}
            canMove={connected && !result && position.turn === match.color}
            pendingMove={pendingMove}
            onMove={move}
          />
          <PlayerBar
            user={user}
            change={result?.ratings?.[match.color]}
            ms={position[`${match.color}_ms`]}
            receivedAt={position.receivedAt}
            running={!result && position.turn === match.color}
          />
          {!result && (
            <button
              disabled={!connected}
              onClick={() => {
                if (window.confirm('Resign this game?')) resign()
              }}
            >
              Resign
            </button>
          )}
        </section>
      )}

      {waitingFor && <Invite link={gameLink(waitingFor)} />}
      {searching && connected && <button onClick={cancelFind}>Cancel</button>}
      {(idle || waitingFor) && (
        <div className="actions">
          <button disabled={!connected} onClick={findGame}>
            Find a 5-minute game
          </button>
          {idle && <button onClick={createGame}>Play a friend</button>}
        </div>
      )}
      {idle && (
        <div className="computer" role="group" aria-labelledby="computer">
          <span id="computer">Play the computer</span>
          <div className="actions">
            {LEVELS.map(([level, name]) => (
              <button key={level} onClick={() => playComputer(level)}>
                {name}
              </button>
            ))}
          </div>
          <small>These games don't change your rating.</small>
        </div>
      )}
    </main>
  )
}

function Invite({ link }: { link: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <section className="invite">
      <label htmlFor="link">Send this link to your opponent:</label>
      <div>
        <input id="link" readOnly value={link} onFocus={(e) => e.target.select()} />
        <button onClick={() => void navigator.clipboard.writeText(link).then(() => setCopied(true))}>
          {copied ? 'Copied' : 'Copy'}
        </button>
      </div>
      <small>To try it alone, open the link in a private window or another browser.</small>
    </section>
  )
}

function statusText({ connected, user, searching, waitingFor, match, position, result }: ChessState): string {
  if (result && match) {
    const reason = result.reason === 'resign' ? 'resignation' : result.reason.replaceAll('_', ' ')
    if (result.result === '1/2-1/2') return `Draw by ${reason}.`
    const winner: Color = result.result === '1-0' ? 'white' : 'black'
    return `You ${winner === match.color ? 'won' : 'lost'} by ${reason}.`
  }
  if (!connected) return user ? 'Connection lost. Reconnecting…' : 'Connecting…'
  if (searching) return 'Looking for an opponent near your rating…'
  if (waitingFor) return 'Waiting for your opponent…'
  if (match && position) {
    if (position.turn === match.color) return 'Your turn.'
    return match.opponent.computer ? 'The computer is thinking…' : "Opponent's turn."
  }
  return `You are playing as ${user?.name} (${user?.rating}).`
}

function other(color: Color): Color {
  return color === 'white' ? 'black' : 'white'
}

export default App
