package chess

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

const StartFEN = "rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1"

const (
	White = 1
	Black = -1
)

const (
	Empty  = 0
	Pawn   = 1
	Knight = 2
	Bishop = 3
	Rook   = 4
	Queen  = 5
	King   = 6
)

const (
	CastleWK = 1 << 0
	CastleWQ = 1 << 1
	CastleBK = 1 << 2
	CastleBQ = 1 << 3
)

type Move struct {
	From      int    `json:"from"`
	To        int    `json:"to"`
	Promotion int    `json:"promotion,omitempty"` // 0 or Knight..Queen
	UCI       string `json:"uci"`
	IsCastle  bool   `json:"is_castle,omitempty"`
	IsEP      bool   `json:"is_ep,omitempty"`
}

type MoveRecord struct {
	UCI          string `json:"uci"`
	SAN          string `json:"san"`
	FENBefore    string `json:"fen_before"`
	FENAfter     string `json:"fen_after"`
	PositionHash string `json:"position_hash"`
	Captured     int    `json:"captured,omitempty"`
	CastlingPrev int    `json:"-"`
	EPPrev       int    `json:"-"`
	HalfMovePrev int    `json:"-"`
}

type Board struct {
	Squares        [64]int // index = rank*8 + file (rank 0 = rank 1 bottom a1..h1, rank 7 = rank 8 a8..h8)
	SideToMove     int
	Castling       int
	EnPassant      int // -1 or 0..63
	HalfMoveClock  int
	FullMoveNumber int
	History        []MoveRecord
	PosCounts      map[string]int
}

func sqIndex(file, rank int) int {
	return rank*8 + file
}

func sqFile(sq int) int {
	return sq % 8
}

func sqRank(sq int) int {
	return sq / 8
}

func SquareToCoord(sq int) string {
	if sq < 0 || sq >= 64 {
		return "-"
	}
	return fmt.Sprintf("%c%c", 'a'+byte(sqFile(sq)), '1'+byte(sqRank(sq)))
}

func CoordToSquare(coord string) (int, error) {
	if len(coord) != 2 {
		return -1, fmt.Errorf("invalid square: %s", coord)
	}
	f := int(coord[0] - 'a')
	r := int(coord[1] - '1')
	if f < 0 || f > 7 || r < 0 || r > 7 {
		return -1, fmt.Errorf("square out of bounds: %s", coord)
	}
	return sqIndex(f, r), nil
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func pieceSide(p int) int {
	if p > 0 {
		return White
	}
	if p < 0 {
		return Black
	}
	return 0
}

func charToPiece(ch byte) (int, bool) {
	switch ch {
	case 'P':
		return Pawn, true
	case 'N':
		return Knight, true
	case 'B':
		return Bishop, true
	case 'R':
		return Rook, true
	case 'Q':
		return Queen, true
	case 'K':
		return King, true
	case 'p':
		return -Pawn, true
	case 'n':
		return -Knight, true
	case 'b':
		return -Bishop, true
	case 'r':
		return -Rook, true
	case 'q':
		return -Queen, true
	case 'k':
		return -King, true
	default:
		return Empty, false
	}
}

func pieceToChar(p int) byte {
	switch p {
	case Pawn:
		return 'P'
	case Knight:
		return 'N'
	case Bishop:
		return 'B'
	case Rook:
		return 'R'
	case Queen:
		return 'Q'
	case King:
		return 'K'
	case -Pawn:
		return 'p'
	case -Knight:
		return 'n'
	case -Bishop:
		return 'b'
	case -Rook:
		return 'r'
	case -Queen:
		return 'q'
	case -King:
		return 'k'
	default:
		return '.'
	}
}

func promoFromChar(ch byte) int {
	switch ch {
	case 'q', 'Q':
		return Queen
	case 'r', 'R':
		return Rook
	case 'b', 'B':
		return Bishop
	case 'n', 'N':
		return Knight
	default:
		return 0
	}
}

func promoToChar(p int) string {
	switch p {
	case Queen:
		return "q"
	case Rook:
		return "r"
	case Bishop:
		return "b"
	case Knight:
		return "n"
	default:
		return ""
	}
}

func NewStartBoard() *Board {
	b, _ := ParseFEN(StartFEN)
	return b
}

func ParseFEN(fen string) (*Board, error) {
	parts := strings.Fields(strings.TrimSpace(fen))
	if len(parts) < 4 {
		return nil, fmt.Errorf("invalid FEN: expected at least 4 fields")
	}

	b := &Board{
		EnPassant:      -1,
		FullMoveNumber: 1,
		PosCounts:      make(map[string]int),
	}

	ranks := strings.Split(parts[0], "/")
	if len(ranks) != 8 {
		return nil, fmt.Errorf("invalid FEN board ranks: got %d", len(ranks))
	}

	for rIdx, rankStr := range ranks {
		rank := 7 - rIdx
		file := 0
		for i := 0; i < len(rankStr); i++ {
			ch := rankStr[i]
			if ch >= '1' && ch <= '8' {
				file += int(ch - '0')
			} else {
				piece, ok := charToPiece(ch)
				if !ok || file > 7 {
					return nil, fmt.Errorf("invalid FEN piece char '%c' at rank %d", ch, rank+1)
				}
				b.Squares[sqIndex(file, rank)] = piece
				file++
			}
		}
		if file != 8 {
			return nil, fmt.Errorf("incomplete FEN rank %d", rank+1)
		}
	}

	switch parts[1] {
	case "w":
		b.SideToMove = White
	case "b":
		b.SideToMove = Black
	default:
		return nil, fmt.Errorf("invalid FEN side to move: %s", parts[1])
	}

	if parts[2] != "-" {
		for i := 0; i < len(parts[2]); i++ {
			switch parts[2][i] {
			case 'K':
				b.Castling |= CastleWK
			case 'Q':
				b.Castling |= CastleWQ
			case 'k':
				b.Castling |= CastleBK
			case 'q':
				b.Castling |= CastleBQ
			default:
				return nil, fmt.Errorf("invalid FEN castling char: %c", parts[2][i])
			}
		}
	}

	if parts[3] != "-" {
		epSq, err := CoordToSquare(parts[3])
		if err != nil {
			return nil, fmt.Errorf("invalid FEN en-passant square: %w", err)
		}
		b.EnPassant = epSq
	}

	if len(parts) >= 5 {
		hm, err := strconv.Atoi(parts[4])
		if err != nil || hm < 0 {
			return nil, fmt.Errorf("invalid halfmove clock")
		}
		b.HalfMoveClock = hm
	}
	if len(parts) >= 6 {
		fm, err := strconv.Atoi(parts[5])
		if err != nil || fm < 1 {
			return nil, fmt.Errorf("invalid fullmove number")
		}
		b.FullMoveNumber = fm
	}

	b.PosCounts[b.RepetitionKey()] = 1
	return b, nil
}

func (b *Board) Clone() *Board {
	cp := &Board{
		Squares:        b.Squares,
		SideToMove:     b.SideToMove,
		Castling:       b.Castling,
		EnPassant:      b.EnPassant,
		HalfMoveClock:  b.HalfMoveClock,
		FullMoveNumber: b.FullMoveNumber,
		History:        append([]MoveRecord(nil), b.History...),
		PosCounts:      make(map[string]int, len(b.PosCounts)),
	}
	for k, v := range b.PosCounts {
		cp.PosCounts[k] = v
	}
	return cp
}

func (b *Board) boardPlacementFEN() string {
	var sb strings.Builder
	for rank := 7; rank >= 0; rank-- {
		empty := 0
		for file := 0; file < 8; file++ {
			p := b.Squares[sqIndex(file, rank)]
			if p == Empty {
				empty++
			} else {
				if empty > 0 {
					sb.WriteByte('0' + byte(empty))
					empty = 0
				}
				sb.WriteByte(pieceToChar(p))
			}
		}
		if empty > 0 {
			sb.WriteByte('0' + byte(empty))
		}
		if rank > 0 {
			sb.WriteByte('/')
		}
	}
	return sb.String()
}

func (b *Board) castlingString() string {
	var sb strings.Builder
	if b.Castling&CastleWK != 0 {
		sb.WriteByte('K')
	}
	if b.Castling&CastleWQ != 0 {
		sb.WriteByte('Q')
	}
	if b.Castling&CastleBK != 0 {
		sb.WriteByte('k')
	}
	if b.Castling&CastleBQ != 0 {
		sb.WriteByte('q')
	}
	if sb.Len() == 0 {
		return "-"
	}
	return sb.String()
}

func (b *Board) RepetitionKey() string {
	side := "w"
	if b.SideToMove == Black {
		side = "b"
	}
	return fmt.Sprintf("%s %s %s %s", b.boardPlacementFEN(), side, b.castlingString(), SquareToCoord(b.EnPassant))
}

func (b *Board) FEN() string {
	return fmt.Sprintf("%s %d %d", b.RepetitionKey(), b.HalfMoveClock, b.FullMoveNumber)
}

func (b *Board) PositionHash() string {
	sum := sha256.Sum256([]byte(b.FEN()))
	return hex.EncodeToString(sum[:8])
}

func (b *Board) FindKing(side int) int {
	target := King * side
	for sq := 0; sq < 64; sq++ {
		if b.Squares[sq] == target {
			return sq
		}
	}
	return -1
}

var knightOffsets = [8][2]int{
	{-2, -1}, {-2, 1}, {-1, -2}, {-1, 2},
	{1, -2}, {1, 2}, {2, -1}, {2, 1},
}

var kingOffsets = [8][2]int{
	{-1, -1}, {-1, 0}, {-1, 1}, {0, -1},
	{0, 1}, {1, -1}, {1, 0}, {1, 1},
}

var orthoDirs = [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
var diagDirs = [4][2]int{{1, 1}, {1, -1}, {-1, 1}, {-1, -1}}

func (b *Board) IsSquareAttacked(sq int, bySide int) bool {
	f0, r0 := sqFile(sq), sqRank(sq)

	// Pawns attacking sq from bySide perspective
	pawnRank := r0 - bySide
	if pawnRank >= 0 && pawnRank <= 7 {
		if f0-1 >= 0 && b.Squares[sqIndex(f0-1, pawnRank)] == Pawn*bySide {
			return true
		}
		if f0+1 <= 7 && b.Squares[sqIndex(f0+1, pawnRank)] == Pawn*bySide {
			return true
		}
	}

	// Knights
	for _, d := range knightOffsets {
		nf, nr := f0+d[0], r0+d[1]
		if nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
			if b.Squares[sqIndex(nf, nr)] == Knight*bySide {
				return true
			}
		}
	}

	// Kings
	for _, d := range kingOffsets {
		nf, nr := f0+d[0], r0+d[1]
		if nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
			if b.Squares[sqIndex(nf, nr)] == King*bySide {
				return true
			}
		}
	}

	// Orthogonal sliders (Rook / Queen)
	for _, d := range orthoDirs {
		nf, nr := f0+d[0], r0+d[1]
		for nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
			p := b.Squares[sqIndex(nf, nr)]
			if p != Empty {
				if p == Rook*bySide || p == Queen*bySide {
					return true
				}
				break
			}
			nf += d[0]
			nr += d[1]
		}
	}

	// Diagonal sliders (Bishop / Queen)
	for _, d := range diagDirs {
		nf, nr := f0+d[0], r0+d[1]
		for nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
			p := b.Squares[sqIndex(nf, nr)]
			if p != Empty {
				if p == Bishop*bySide || p == Queen*bySide {
					return true
				}
				break
			}
			nf += d[0]
			nr += d[1]
		}
	}

	return false
}

func (b *Board) InCheck(side int) bool {
	ksq := b.FindKing(side)
	if ksq < 0 {
		return false
	}
	return b.IsSquareAttacked(ksq, -side)
}

func (b *Board) pseudoMoves() []Move {
	moves := make([]Move, 0, 48)
	side := b.SideToMove

	for sq := 0; sq < 64; sq++ {
		p := b.Squares[sq]
		if pieceSide(p) != side {
			continue
		}
		f0, r0 := sqFile(sq), sqRank(sq)
		ptype := absInt(p)

		switch ptype {
		case Pawn:
			dir := side
			startRank := 1
			promoRank := 7
			if side == Black {
				startRank = 6
				promoRank = 0
			}
			nr := r0 + dir
			if nr >= 0 && nr <= 7 {
				fwd := sqIndex(f0, nr)
				if b.Squares[fwd] == Empty {
					if nr == promoRank {
						for _, promo := range []int{Queen, Rook, Bishop, Knight} {
							moves = append(moves, Move{From: sq, To: fwd, Promotion: promo, UCI: SquareToCoord(sq) + SquareToCoord(fwd) + promoToChar(promo)})
						}
					} else {
						moves = append(moves, Move{From: sq, To: fwd, UCI: SquareToCoord(sq) + SquareToCoord(fwd)})
						if r0 == startRank {
							fwd2 := sqIndex(f0, r0+2*dir)
							if b.Squares[fwd2] == Empty {
								moves = append(moves, Move{From: sq, To: fwd2, UCI: SquareToCoord(sq) + SquareToCoord(fwd2)})
							}
						}
					}
				}
				for _, df := range []int{-1, 1} {
					nf := f0 + df
					if nf >= 0 && nf <= 7 {
						capSq := sqIndex(nf, nr)
						if pieceSide(b.Squares[capSq]) == -side {
							if nr == promoRank {
								for _, promo := range []int{Queen, Rook, Bishop, Knight} {
									moves = append(moves, Move{From: sq, To: capSq, Promotion: promo, UCI: SquareToCoord(sq) + SquareToCoord(capSq) + promoToChar(promo)})
								}
							} else {
								moves = append(moves, Move{From: sq, To: capSq, UCI: SquareToCoord(sq) + SquareToCoord(capSq)})
							}
						} else if capSq == b.EnPassant {
							moves = append(moves, Move{From: sq, To: capSq, IsEP: true, UCI: SquareToCoord(sq) + SquareToCoord(capSq)})
						}
					}
				}
			}

		case Knight:
			for _, d := range knightOffsets {
				nf, nr := f0+d[0], r0+d[1]
				if nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
					to := sqIndex(nf, nr)
					if pieceSide(b.Squares[to]) != side {
						moves = append(moves, Move{From: sq, To: to, UCI: SquareToCoord(sq) + SquareToCoord(to)})
					}
				}
			}

		case Bishop, Rook, Queen:
			var dirs [][2]int
			if ptype == Bishop {
				dirs = diagDirs[:]
			} else if ptype == Rook {
				dirs = orthoDirs[:]
			} else {
				dirs = append(append([][2]int{}, orthoDirs[:]...), diagDirs[:]...)
			}
			for _, d := range dirs {
				nf, nr := f0+d[0], r0+d[1]
				for nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
					to := sqIndex(nf, nr)
					targetSide := pieceSide(b.Squares[to])
					if targetSide == Empty {
						moves = append(moves, Move{From: sq, To: to, UCI: SquareToCoord(sq) + SquareToCoord(to)})
					} else {
						if targetSide == -side {
							moves = append(moves, Move{From: sq, To: to, UCI: SquareToCoord(sq) + SquareToCoord(to)})
						}
						break
					}
					nf += d[0]
					nr += d[1]
				}
			}

		case King:
			for _, d := range kingOffsets {
				nf, nr := f0+d[0], r0+d[1]
				if nf >= 0 && nf <= 7 && nr >= 0 && nr <= 7 {
					to := sqIndex(nf, nr)
					if pieceSide(b.Squares[to]) != side {
						moves = append(moves, Move{From: sq, To: to, UCI: SquareToCoord(sq) + SquareToCoord(to)})
					}
				}
			}
			// Castling checks (must verify empty squares & non-attacked transit)
			if side == White && sq == sqIndex(4, 0) && !b.InCheck(White) {
				if b.Castling&CastleWK != 0 &&
					b.Squares[sqIndex(5, 0)] == Empty &&
					b.Squares[sqIndex(6, 0)] == Empty &&
					b.Squares[sqIndex(7, 0)] == Rook &&
					!b.IsSquareAttacked(sqIndex(5, 0), Black) &&
					!b.IsSquareAttacked(sqIndex(6, 0), Black) {
					moves = append(moves, Move{From: sq, To: sqIndex(6, 0), IsCastle: true, UCI: "e1g1"})
				}
				if b.Castling&CastleWQ != 0 &&
					b.Squares[sqIndex(3, 0)] == Empty &&
					b.Squares[sqIndex(2, 0)] == Empty &&
					b.Squares[sqIndex(1, 0)] == Empty &&
					b.Squares[sqIndex(0, 0)] == Rook &&
					!b.IsSquareAttacked(sqIndex(3, 0), Black) &&
					!b.IsSquareAttacked(sqIndex(2, 0), Black) {
					moves = append(moves, Move{From: sq, To: sqIndex(2, 0), IsCastle: true, UCI: "e1c1"})
				}
			}
			if side == Black && sq == sqIndex(4, 7) && !b.InCheck(Black) {
				if b.Castling&CastleBK != 0 &&
					b.Squares[sqIndex(5, 7)] == Empty &&
					b.Squares[sqIndex(6, 7)] == Empty &&
					b.Squares[sqIndex(7, 7)] == -Rook &&
					!b.IsSquareAttacked(sqIndex(5, 7), White) &&
					!b.IsSquareAttacked(sqIndex(6, 7), White) {
					moves = append(moves, Move{From: sq, To: sqIndex(6, 7), IsCastle: true, UCI: "e8g8"})
				}
				if b.Castling&CastleBQ != 0 &&
					b.Squares[sqIndex(3, 7)] == Empty &&
					b.Squares[sqIndex(2, 7)] == Empty &&
					b.Squares[sqIndex(1, 7)] == Empty &&
					b.Squares[sqIndex(0, 7)] == -Rook &&
					!b.IsSquareAttacked(sqIndex(3, 7), White) &&
					!b.IsSquareAttacked(sqIndex(2, 7), White) {
					moves = append(moves, Move{From: sq, To: sqIndex(2, 7), IsCastle: true, UCI: "e8c8"})
				}
			}
		}
	}

	return moves
}

func (b *Board) applyRawMove(m Move) (captured int) {
	moving := b.Squares[m.From]
	side := b.SideToMove
	captured = b.Squares[m.To]

	if m.IsEP {
		epCapSq := sqIndex(sqFile(m.To), sqRank(m.From))
		captured = b.Squares[epCapSq]
		b.Squares[epCapSq] = Empty
	}

	b.Squares[m.To] = moving
	if m.Promotion != 0 {
		b.Squares[m.To] = m.Promotion * side
	}
	b.Squares[m.From] = Empty

	if m.IsCastle {
		rank := sqRank(m.From)
		if sqFile(m.To) == 6 {
			b.Squares[sqIndex(5, rank)] = b.Squares[sqIndex(7, rank)]
			b.Squares[sqIndex(7, rank)] = Empty
		} else if sqFile(m.To) == 2 {
			b.Squares[sqIndex(3, rank)] = b.Squares[sqIndex(0, rank)]
			b.Squares[sqIndex(0, rank)] = Empty
		}
	}

	// Update castling rights on king/rook move or rook capture
	if absInt(moving) == King {
		if side == White {
			b.Castling &^= CastleWK | CastleWQ
		} else {
			b.Castling &^= CastleBK | CastleBQ
		}
	}
	switch m.From {
	case sqIndex(7, 0):
		b.Castling &^= CastleWK
	case sqIndex(0, 0):
		b.Castling &^= CastleWQ
	case sqIndex(7, 7):
		b.Castling &^= CastleBK
	case sqIndex(0, 7):
		b.Castling &^= CastleBQ
	}
	switch m.To {
	case sqIndex(7, 0):
		b.Castling &^= CastleWK
	case sqIndex(0, 0):
		b.Castling &^= CastleWQ
	case sqIndex(7, 7):
		b.Castling &^= CastleBK
	case sqIndex(0, 7):
		b.Castling &^= CastleBQ
	}

	// En passant square
	b.EnPassant = -1
	if absInt(moving) == Pawn && absInt(sqRank(m.To)-sqRank(m.From)) == 2 {
		b.EnPassant = sqIndex(sqFile(m.From), (sqRank(m.From)+sqRank(m.To))/2)
	}

	// Halfmove & fullmove clocks
	if absInt(moving) == Pawn || captured != Empty {
		b.HalfMoveClock = 0
	} else {
		b.HalfMoveClock++
	}
	if side == Black {
		b.FullMoveNumber++
	}
	b.SideToMove = -side
	return captured
}

func (b *Board) LegalMoves() []Move {
	pseudos := b.pseudoMoves()
	legal := make([]Move, 0, len(pseudos))
	side := b.SideToMove

	for _, m := range pseudos {
		testBoard := *b
		testBoard.History = nil
		testBoard.PosCounts = nil
		testBoard.applyRawMove(m)
		if !testBoard.InCheck(side) {
			legal = append(legal, m)
		}
	}
	return legal
}

func (b *Board) formatSAN(m Move, legal []Move, captured int, postInCheck bool, postNoMoves bool) string {
	if m.IsCastle {
		base := "O-O"
		if sqFile(m.To) == 2 {
			base = "O-O-O"
		}
		if postNoMoves && postInCheck {
			return base + "#"
		}
		if postInCheck {
			return base + "+"
		}
		return base
	}

	moving := absInt(b.Squares[m.From])
	var sb strings.Builder
	isCap := captured != Empty || m.IsEP

	if moving == Pawn {
		if isCap {
			sb.WriteByte('a' + byte(sqFile(m.From)))
			sb.WriteByte('x')
		}
		sb.WriteString(SquareToCoord(m.To))
		if m.Promotion != 0 {
			sb.WriteByte('=')
			sb.WriteByte(pieceToChar(m.Promotion))
		}
	} else {
		sb.WriteByte(pieceToChar(moving))
		// Disambiguation across same piece type targeting m.To
		needFile, needRank := false, false
		for _, om := range legal {
			if om.From == m.From || om.To != m.To {
				continue
			}
			if absInt(b.Squares[om.From]) == moving {
				if sqFile(om.From) != sqFile(m.From) {
					needFile = true
				} else if sqRank(om.From) != sqRank(m.From) {
					needRank = true
				} else {
					needFile = true
					needRank = true
				}
			}
		}
		if needFile {
			sb.WriteByte('a' + byte(sqFile(m.From)))
		}
		if needRank {
			sb.WriteByte('1' + byte(sqRank(m.From)))
		}
		if isCap {
			sb.WriteByte('x')
		}
		sb.WriteString(SquareToCoord(m.To))
	}

	if postNoMoves && postInCheck {
		sb.WriteByte('#')
	} else if postInCheck {
		sb.WriteByte('+')
	}
	return sb.String()
}

func (b *Board) ApplyUCIMove(uci string) (MoveRecord, error) {
	norm := strings.ToLower(strings.TrimSpace(uci))
	if len(norm) < 4 || len(norm) > 5 {
		return MoveRecord{}, fmt.Errorf("invalid UCI move format: %s", uci)
	}

	legal := b.LegalMoves()
	var matched *Move
	for i := range legal {
		if legal[i].UCI == norm {
			matched = &legal[i]
			break
		}
	}
	if matched == nil {
		return MoveRecord{}, fmt.Errorf("illegal move: %s", uci)
	}

	fenBefore := b.FEN()
	castlingPrev := b.Castling
	epPrev := b.EnPassant
	halfPrev := b.HalfMoveClock

	// Precompute post-move check state on clone for SAN formatting
	afterPreview := b.Clone()
	captured := afterPreview.applyRawMove(*matched)
	postInCheck := afterPreview.InCheck(afterPreview.SideToMove)
	postNoMoves := len(afterPreview.LegalMoves()) == 0
	san := b.formatSAN(*matched, legal, captured, postInCheck, postNoMoves)

	// Commit to board
	b.applyRawMove(*matched)
	key := b.RepetitionKey()
	b.PosCounts[key]++

	rec := MoveRecord{
		UCI:          matched.UCI,
		SAN:          san,
		FENBefore:    fenBefore,
		FENAfter:     b.FEN(),
		PositionHash: b.PositionHash(),
		Captured:     captured,
		CastlingPrev: castlingPrev,
		EPPrev:       epPrev,
		HalfMovePrev: halfPrev,
	}
	b.History = append(b.History, rec)
	return rec, nil
}

func (b *Board) Undo() error {
	if len(b.History) == 0 {
		return fmt.Errorf("no moves to undo")
	}
	last := b.History[len(b.History)-1]
	restored, err := ParseFEN(last.FENBefore)
	if err != nil {
		return err
	}
	curKey := b.RepetitionKey()
	if cnt := b.PosCounts[curKey]; cnt > 1 {
		b.PosCounts[curKey] = cnt - 1
	} else {
		delete(b.PosCounts, curKey)
	}
	b.Squares = restored.Squares
	b.SideToMove = restored.SideToMove
	b.Castling = restored.Castling
	b.EnPassant = restored.EnPassant
	b.HalfMoveClock = restored.HalfMoveClock
	b.FullMoveNumber = restored.FullMoveNumber
	b.History = b.History[:len(b.History)-1]
	return nil
}

func (b *Board) HasInsufficientMaterial() bool {
	var whiteMinors, blackMinors int
	var whiteBishopColor, blackBishopColor = -1, -1
	for sq := 0; sq < 64; sq++ {
		p := b.Squares[sq]
		if p == Empty || absInt(p) == King {
			continue
		}
		pt := absInt(p)
		if pt == Pawn || pt == Rook || pt == Queen {
			return false
		}
		if p > 0 {
			whiteMinors++
			if pt == Bishop {
				whiteBishopColor = (sqFile(sq) + sqRank(sq)) % 2
			}
		} else {
			blackMinors++
			if pt == Bishop {
				blackBishopColor = (sqFile(sq) + sqRank(sq)) % 2
			}
		}
	}
	if whiteMinors == 0 && blackMinors == 0 {
		return true
	}
	if (whiteMinors == 1 && blackMinors == 0) || (whiteMinors == 0 && blackMinors == 1) {
		return true
	}
	if whiteMinors == 1 && blackMinors == 1 && whiteBishopColor != -1 && whiteBishopColor == blackBishopColor {
		return true
	}
	return false
}

func (b *Board) Status() (state string, winner string) {
	legal := b.LegalMoves()
	inCheck := b.InCheck(b.SideToMove)

	if len(legal) == 0 {
		if inCheck {
			if b.SideToMove == White {
				return "checkmate", "black"
			}
			return "checkmate", "white"
		}
		return "stalemate", "draw"
	}
	if b.HalfMoveClock >= 100 {
		return "draw_fifty_move", "draw"
	}
	if b.PosCounts[b.RepetitionKey()] >= 3 {
		return "draw_repetition", "draw"
	}
	if b.HasInsufficientMaterial() {
		return "draw_insufficient_material", "draw"
	}
	if inCheck {
		return "check", ""
	}
	return "ongoing", ""
}

func (b *Board) PGN(whiteName, blackName string) string {
	status, winner := b.Status()
	resultTag := "*"
	switch {
	case winner == "white":
		resultTag = "1-0"
	case winner == "black":
		resultTag = "0-1"
	case winner == "draw":
		resultTag = "1/2-1/2"
	}
	var sb strings.Builder
	sb.WriteString("[Event \"NychieLab Rook Match\"]\n")
	sb.WriteString("[Site \"Lenovo Tab 7 Appliance\"]\n")
	sb.WriteString(fmt.Sprintf("[White \"%s\"]\n", whiteName))
	sb.WriteString(fmt.Sprintf("[Black \"%s\"]\n", blackName))
	sb.WriteString(fmt.Sprintf("[Result \"%s\"]\n\n", resultTag))

	for i, h := range b.History {
		if i%2 == 0 {
			sb.WriteString(fmt.Sprintf("%d. %s", (i/2)+1, h.SAN))
		} else {
			sb.WriteString(fmt.Sprintf(" %s ", h.SAN))
		}
	}
	if resultTag != "*" || status != "ongoing" {
		sb.WriteString(" " + resultTag)
	}
	return strings.TrimSpace(sb.String())
}
