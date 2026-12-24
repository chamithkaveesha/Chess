// The messages of internal/ws/protocol.go that the client uses.

export type Color = 'white' | 'black'

export interface User {
  id: string
  name: string
  rating: number
}

export interface Position {
  game_id: string
  fen: string
  ply: number
  turn: Color
  white_ms: number
  black_ms: number
}

export type ServerMessage =
  | { type: 'welcome'; user: User; game_id?: string }
  | { type: 'created'; game_id: string; tc: string }
  | { type: 'matched'; game_id: string; tc: string; color: Color; opponent: User }
  | ({ type: 'state'; moves: string[] } & Position)
  | ({ type: 'moved'; uci: string } & Position)
  | ({ type: 'game_over'; result: string; reason: string } & Position)
  | { type: 'error'; code: string; message: string }

export type ClientMessage =
  | { type: 'hello'; token: string }
  | { type: 'create_game'; tc: string }
  | { type: 'join_game'; game_id: string }
  | { type: 'move'; game_id: string; ply: number; uci: string }
