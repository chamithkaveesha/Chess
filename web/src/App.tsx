import { Chessboard } from 'react-chessboard'

// The server owns the game: the client only renders the FEN it receives in
// `state` and `moved` messages and sends moves back as UCI (e.g. "e2e4").
const START_FEN = 'rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1'

function App() {
  return (
    <main className="app">
      <h1>Chess</h1>
      <div className="board">
        <Chessboard options={{ position: START_FEN, allowDragging: false }} />
      </div>
    </main>
  )
}

export default App
