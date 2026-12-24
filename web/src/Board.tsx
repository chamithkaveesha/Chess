import { useState } from 'react'
import { Chessboard, fenStringToPositionObject } from 'react-chessboard'
import type { Color, Position } from './protocol'

const PROMOTIONS = [
  ['q', 'Queen'],
  ['r', 'Rook'],
  ['b', 'Bishop'],
  ['n', 'Knight'],
] as const

interface Props {
  position: Position
  color: Color
  /** False while the player must not move: not their turn, or game over. */
  canMove: boolean
  pendingMove: string | null
  onMove: (uci: string) => void
}

// The server decides what is legal. The board only shows a dropped piece on its
// new square until the server accepts the move or rejects it.
export function Board({ position, color, canMove, pendingMove, onMove }: Props) {
  // A pawn move to the last rank, waiting for the player to choose a piece.
  const [promotion, setPromotion] = useState<{ uci: string; ply: number } | null>(null)
  const promoting = canMove && promotion?.ply === position.ply ? promotion.uci : null

  const pieces = fenStringToPositionObject(position.fen, 8, 8)
  const shown = pendingMove ?? promoting
  if (shown) {
    const from = shown.slice(0, 2)
    const to = shown.slice(2, 4)
    pieces[to] = shown[4] ? { pieceType: color[0] + shown[4].toUpperCase() } : pieces[from]
    delete pieces[from]
  }

  return (
    <div className="board">
      <Chessboard
        options={{
          position: pieces,
          boardOrientation: color,
          allowDragging: canMove && !shown,
          canDragPiece: ({ piece }) => piece.pieceType[0] === color[0],
          onPieceDrop: ({ piece, sourceSquare, targetSquare }) => {
            if (!targetSquare || targetSquare === sourceSquare) return false
            const uci = sourceSquare + targetSquare
            const lastRank = color === 'white' ? '8' : '1'
            if (piece.pieceType[1] === 'P' && targetSquare[1] === lastRank) {
              setPromotion({ uci, ply: position.ply })
            } else {
              onMove(uci)
            }
            return true
          },
        }}
      />
      {promoting && (
        <div className="promotion" role="group" aria-label="Promote to">
          {PROMOTIONS.map(([letter, name]) => (
            <button
              key={letter}
              onClick={() => {
                setPromotion(null)
                onMove(promoting + letter)
              }}
            >
              {name}
            </button>
          ))}
          <button onClick={() => setPromotion(null)}>Cancel</button>
        </div>
      )}
    </div>
  )
}
