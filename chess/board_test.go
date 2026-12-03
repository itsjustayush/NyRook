package chess

import (
	"testing"
)

func perft(b *Board, depth int) int {
	if depth == 0 {
		return 1
	}
	moves := b.LegalMoves()
	if depth == 1 {
		return len(moves)
	}
	nodes := 0
	for _, m := range moves {
		next := b.Clone()
		next.History = nil
		next.PosCounts = nil
		next.applyRawMove(m)
		nodes += perft(next, depth-1)
	}
	return nodes
}

func TestPerftStartPos(t *testing.T) {
	b := NewStartBoard()
	if got := perft(b, 1); got != 20 {
		t.Fatalf("perft(1) = %d, want 20", got)
	}
	if got := perft(b, 2); got != 400 {
		t.Fatalf("perft(2) = %d, want 400", got)
	}
	if got := perft(b, 3); got != 8902 {
		t.Fatalf("perft(3) = %d, want 8902", got)
	}
}

func TestPerftKiwipete(t *testing.T) {
	// Famous stress-test FEN containing castling, promotions, en passant, pins
	kiwi := "r3k2r/p1ppqpb1/bn2pnp1/3PN3/1p2P3/2N2Q1p/PPPBBPPP/R3K2R w KQkq - 0 1"
	b, err := ParseFEN(kiwi)
	if err != nil {
		t.Fatalf("ParseFEN failed: %v", err)
	}
	if got := perft(b, 1); got != 48 {
		t.Fatalf("kiwipete perft(1) = %d, want 48", got)
	}
	if got := perft(b, 2); got != 2039 {
		t.Fatalf("kiwipete perft(2) = %d, want 2039", got)
	}
}

func TestCastlingThroughCheckRejected(t *testing.T) {
	// Black rook on f8 attacks f1, so White cannot castle kingside (e1g1), but CAN castle queenside (e1c1)
	fen := "5r2/8/8/8/8/8/8/R3K2R w KQ - 0 1"
	b, err := ParseFEN(fen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyUCIMove("e1g1"); err == nil {
		t.Fatalf("expected castling through check e1g1 to be rejected")
	}
	if _, err := b.ApplyUCIMove("e1c1"); err != nil {
		t.Fatalf("expected legal queenside castle e1c1 to succeed, got %v", err)
	}
}

func TestEnPassantDiscoveredHorizontalPinRejected(t *testing.T) {
	// Horizontal pin test: white king a5, white pawn e5, black pawn d5, black rook h5 -> e5d6 leaves king exposed!
	fen := "8/8/8/K2pP2r/8/8/8/4k3 w - d6 0 1"
	b, err := ParseFEN(fen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApplyUCIMove("e5d6"); err == nil {
		t.Fatalf("expected pinned en-passant e5d6 to be rejected")
	}
}

func TestPromotionEnPassantAndScholarsMate(t *testing.T) {
	// Test Promotion
	promoBoard, _ := ParseFEN("4k3/P7/8/8/8/8/8/4K3 w - - 0 1")
	rec, err := promoBoard.ApplyUCIMove("a7a8n")
	if err != nil {
		t.Fatalf("underpromotion failed: %v", err)
	}
	if rec.SAN != "a8=N+" && rec.SAN != "a8=N" {
		t.Fatalf("unexpected promotion SAN: %s", rec.SAN)
	}

	// Test Legal En Passant
	epBoard, _ := ParseFEN("4k3/8/8/3pP3/8/8/8/4K3 w - d6 0 1")
	if _, err := epBoard.ApplyUCIMove("e5d6"); err != nil {
		t.Fatalf("legal en passant failed: %v", err)
	}
	if epBoard.Squares[sqIndex(3, 4)] != Empty {
		t.Fatalf("captured en passant pawn at d5 should be cleared")
	}

	// Test Scholar's Mate
	b := NewStartBoard()
	for _, uci := range []string{"e2e4", "e7e5", "d1h5", "b8c6", "f1c4", "g8f6", "h5f7"} {
		if _, err := b.ApplyUCIMove(uci); err != nil {
			t.Fatalf("move %s failed: %v", uci, err)
		}
	}
	status, winner := b.Status()
	if status != "checkmate" || winner != "white" {
		t.Fatalf("expected checkmate/white, got %s/%s", status, winner)
	}
}

func TestStalemateAndThreefoldRepetitionAndUndo(t *testing.T) {
	// Stalemate: Black king on h8, White Queen g6, White King f7 -> black to move has no legal moves and is not in check
	stale, _ := ParseFEN("7k/5K2/6Q1/8/8/8/8/8 b - - 0 1")
	st, w := stale.Status()
	if st != "stalemate" || w != "draw" {
		t.Fatalf("expected stalemate/draw, got %s/%s", st, w)
	}

	// Threefold repetition & Undo
	b := NewStartBoard()
	seq := []string{"g1f3", "g8f6", "f3g1", "f6g8", "g1f3", "g8f6", "f3g1", "f6g8"}
	for _, mv := range seq {
		if _, err := b.ApplyUCIMove(mv); err != nil {
			t.Fatalf("repeat move %s failed: %v", mv, err)
		}
	}
	st, w = b.Status()
	if st != "draw_repetition" || w != "draw" {
		t.Fatalf("expected draw_repetition, got %s/%s", st, w)
	}

	if err := b.Undo(); err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	st, _ = b.Status()
	if st != "ongoing" {
		t.Fatalf("expected ongoing after undo, got %s", st)
	}
}

func TestParseUCILine(t *testing.T) {
	line := "info depth 14 seldepth 18 multipv 1 score cp 72 nodes 482931 nps 24100 time 1200 pv e2e4 e7e5 g1f3"
	info, ok := ParseUCIInfoLine(line, StartFEN)
	if !ok {
		t.Fatalf("expected valid UCI line parse")
	}
	if info.Depth != 14 || *info.ScoreCP != 72 || info.BestMove != "e2e4" || len(info.PV) != 3 {
		t.Fatalf("unexpected parsed info: %+v", info)
	}
}
