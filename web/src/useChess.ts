import { useEffect, useReducer, useRef } from 'react'
import type { ClientMessage, Position, ServerMessage, User } from './protocol'

const TOKEN_KEY = 'chess.token'
const RETRY_MS = 2000

type Matched = Extract<ServerMessage, { type: 'matched' }>

export interface ChessState {
  connected: boolean
  user: User | null
  /** Id of the game we created, while it waits for an opponent. */
  waitingFor: string | null
  match: Matched | null
  /** The server's latest position, and when it arrived (performance.now()). */
  position: (Position & { receivedAt: number }) | null
  result: { result: string; reason: string } | null
  /** Our move, shown on the board until the server answers. */
  pendingMove: string | null
  notice: string | null
}

type Action =
  | { type: 'server'; message: ServerMessage; at: number }
  | { type: 'disconnected' }
  | { type: 'move_sent'; uci: string }

const initialState: ChessState = {
  connected: false,
  user: null,
  waitingFor: null,
  match: null,
  position: null,
  result: null,
  pendingMove: null,
  notice: null,
}

function reducer(s: ChessState, a: Action): ChessState {
  switch (a.type) {
    case 'disconnected':
      return { ...s, connected: false, pendingMove: null }
    case 'move_sent':
      return { ...s, pendingMove: a.uci, notice: null }
    case 'server':
      return receive(s, a.message, a.at)
  }
}

function receive(s: ChessState, m: ServerMessage, at: number): ChessState {
  switch (m.type) {
    case 'welcome': {
      const next = { ...s, connected: true, user: m.user, waitingFor: null }
      if (!m.game_id && s.match && !s.result) {
        // We were playing, but the server no longer knows the game.
        return { ...next, match: null, position: null, notice: 'Your game ended while you were disconnected.' }
      }
      return next
    }
    case 'created':
      return { ...s, waitingFor: m.game_id, match: null, position: null, result: null, notice: null }
    case 'matched':
      return {
        ...s,
        waitingFor: null,
        match: m,
        position: s.position?.game_id === m.game_id ? s.position : null,
        result: null,
        notice: null,
      }
    case 'state':
    case 'moved':
      return { ...s, position: { ...m, receivedAt: at }, pendingMove: null, notice: null }
    case 'game_over':
      return {
        ...s,
        position: { ...m, receivedAt: at },
        result: { result: m.result, reason: m.reason },
        pendingMove: null,
        notice: null,
      }
    case 'error':
      return { ...s, pendingMove: null, notice: errorText(m.code, m.message) }
  }
}

function errorText(code: string, message: string): string {
  switch (code) {
    case 'illegal_move':
      return "That move isn't legal."
    case 'game_not_found':
      return 'That game has already started or no longer exists.'
    case 'opponent_away':
      return "The player who sent this link isn't connected right now. Reload to try again."
    default:
      return `Something went wrong: ${message}.`
  }
}

function linkedGame(): string | null {
  return new URLSearchParams(location.search).get('game')
}

export function gameLink(id: string): string {
  return `${location.origin}/?game=${encodeURIComponent(id)}`
}

function setLinkedGame(id: string | null) {
  history.replaceState(null, '', id ? gameLink(id) : '/')
}

// Shared by concurrent callers, so that two of them never make two accounts.
let guestRequest: Promise<string> | null = null

function guestToken(): Promise<string> {
  const saved = localStorage.getItem(TOKEN_KEY)
  if (saved) return Promise.resolve(saved)
  guestRequest ??= createGuest().finally(() => {
    guestRequest = null
  })
  return guestRequest
}

async function createGuest(): Promise<string> {
  const res = await fetch('/api/guest', { method: 'POST' })
  if (!res.ok) throw new Error(`guest account: HTTP ${res.status}`)
  const { token } = (await res.json()) as { token: string }
  localStorage.setItem(TOKEN_KEY, token)
  return token
}

/** Keeps one connection to the server open and tracks what it says. */
export function useChess() {
  const [state, dispatch] = useReducer(reducer, initialState)
  const socket = useRef<WebSocket | null>(null)

  useEffect(() => {
    let stopped = false
    let retry: number | undefined

    const reconnectLater = () => {
      if (!stopped) retry = window.setTimeout(connect, RETRY_MS)
    }

    async function connect() {
      let token: string
      try {
        token = await guestToken()
      } catch {
        reconnectLater()
        return
      }
      if (stopped) return

      const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
      const ws = new WebSocket(`${scheme}://${location.host}/ws`)
      const send = (m: ClientMessage) => ws.send(JSON.stringify(m))
      socket.current = ws

      ws.onopen = () => send({ type: 'hello', token })
      ws.onmessage = (event) => {
        if (stopped) return
        const message = JSON.parse(event.data as string) as ServerMessage
        const linked = linkedGame()
        if (message.type === 'welcome' && !message.game_id && linked) {
          send({ type: 'join_game', game_id: linked })
        } else if (message.type === 'created') {
          setLinkedGame(message.game_id)
        } else if (message.type === 'matched') {
          setLinkedGame(null)
        } else if (message.type === 'error' && message.code === 'game_not_found') {
          setLinkedGame(null)
        } else if (message.type === 'error' && message.code === 'bad_token') {
          // The server closes the connection; we come back as a new guest.
          localStorage.removeItem(TOKEN_KEY)
          return
        }
        dispatch({ type: 'server', message, at: performance.now() })
      }
      ws.onclose = () => {
        if (stopped) return
        dispatch({ type: 'disconnected' })
        reconnectLater()
      }
    }

    void connect()
    return () => {
      stopped = true
      window.clearTimeout(retry)
      socket.current?.close()
    }
  }, [])

  function send(m: ClientMessage) {
    if (socket.current?.readyState === WebSocket.OPEN) socket.current.send(JSON.stringify(m))
  }

  return {
    state,
    createGame: () => send({ type: 'create_game', tc: '5+0' }),
    move: (uci: string) => {
      if (!state.position) return
      send({ type: 'move', game_id: state.position.game_id, ply: state.position.ply + 1, uci })
      dispatch({ type: 'move_sent', uci })
    },
  }
}
