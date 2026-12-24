// The messages of internal/ws/protocol.go that the client uses.

export type Color = 'white' | 'black'

export interface User {
  id: string
  name: string
  rating: number
  /** The computer: its rating says nothing, and the game is unrated. */
  computer?: boolean
}

export type Level = 'easy' | 'medium' | 'hard'

export interface Position {
  game_id: string
  fen: string
  ply: number
  turn: Color
  white_ms: number
  black_ms: number
}

export interface RatingChange {
  before: number
  after: number
}

export type ServerMessage =
  | { type: 'welcome'; user: User; game_id?: string }
  | { type: 'searching'; tc: string }
  | { type: 'search_cancelled' }
  | { type: 'created'; game_id: string; tc: string }
  | { type: 'matched'; game_id: string; tc: string; color: Color; opponent: User }
  | ({ type: 'state'; moves: string[] } & Position)
  | ({ type: 'moved'; uci: string } & Position)
  | ({ type: 'game_over'; result: string; reason: string; ratings?: Record<Color, RatingChange> } & Position)
  | { type: 'error'; code: string; message: string }

export type ClientMessage =
  | { type: 'hello'; token: string }
  | { type: 'find_game'; tc: string }
  | { type: 'cancel_find'; tc: string }
  | { type: 'create_game'; tc: string }
  | { type: 'join_game'; game_id: string }
  | { type: 'play_computer'; tc: string; level: Level }
  | { type: 'move'; game_id: string; ply: number; uci: string }
  | { type: 'resign'; game_id: string }
