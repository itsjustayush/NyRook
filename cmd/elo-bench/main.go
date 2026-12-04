package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"time"

	"nyrook/chess"
)

func main() {
	modelPath := flag.String("model", "E:/Projects/NychieChess/models/nychiechess_v1.ncw", "Path to .ncw weights")
	sfPath := flag.String("stockfish", "", "Optional path to Stockfish binary (if empty, plays against random-legal baseline)")
	sfElo := flag.Int("sf-elo", 1400, "Stockfish UCI_Elo when -stockfish is provided")
	games := flag.Int("games", 4, "Number of alternating-color games")
	maxPlies := flag.Int("max-plies", 80, "Max plies per game")
	flag.Parse()

	eng := chess.NewNychieChessEngine(*modelPath)
	if st := eng.Status(); st["available"] != true {
		fmt.Fprintf(os.Stderr, "Model not found: %s\n", *modelPath)
		os.Exit(1)
	}

	var sf *chess.StockfishSupervisor
	if *sfPath != "" {
		sf = chess.NewStockfishSupervisor(*sfPath, 1, 16, 120*time.Second)
		defer sf.StopEngine()
	}

	wins, draws, losses := 0, 0, 0
	var totalLatencyMs int64
	var totalMoves int

	for g := 0; g < *games; g++ {
		nychieWhite := (g % 2) == 0
		b := chess.NewStartBoard()
		plies := 0

		for plies < *maxPlies {
			st, _ := b.Status()
			if st != "ongoing" && st != "check" {
				break
			}
			isNychieTurn := (b.SideToMove == chess.White && nychieWhite) || (b.SideToMove == chess.Black && !nychieWhite)
			var uci string
			if isNychieTurn {
				res, err := eng.ChooseMove(b, 0.15)
				if err != nil {
					break
				}
				uci = res.BestMove
				totalLatencyMs += res.LatencyMs
				totalMoves++
			} else if sf != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				res, err := sf.Analyze(ctx, b.FEN(), 150, nil)
				cancel()
				if err != nil || res.BestMove == "" {
					break
				}
				uci = res.BestMove
			} else {
				legal := b.LegalMoves()
				if len(legal) == 0 {
					break
				}
				uci = legal[(g*7+plies)%len(legal)].UCI
			}
			if _, err := b.ApplyUCIMove(uci); err != nil {
				break
			}
			plies++
		}

		st, winner := b.Status()
		score := 0.5
		if st == "checkmate" {
			if (winner == "white" && nychieWhite) || (winner == "black" && !nychieWhite) {
				wins++
				score = 1.0
			} else {
				losses++
				score = 0.0
			}
		} else {
			draws++
		}
		fmt.Printf("Game %d/%d (Nychie=%s) -> %s (%s) in %d plies [score=%.1f]\n",
			g+1, *games, map[bool]string{true: "W", false: "B"}[nychieWhite], st, winner, plies, score)
	}

	total := float64(wins + draws + losses)
	pts := float64(wins) + 0.5*float64(draws)
	pct := pts / math.Max(total, 1.0)
	clamped := math.Min(math.Max(pct, 0.01), 0.99)
	eloDiff := -400.0 * math.Log10(1.0/clamped-1.0)
	baseElo := 1000
	if sf != nil {
		baseElo = *sfElo
	}
	avgLat := float64(totalLatencyMs) / math.Max(float64(totalMoves), 1.0)

	fmt.Printf("\n=== ELO BENCHMARK SUMMARY ===\n")
	fmt.Printf("W/D/L: %d / %d / %d (Score: %.1f%%)\n", wins, draws, losses, pct*100)
	fmt.Printf("Opponent Baseline Elo: %d | Estimated NychieChess Elo: %.0f (diff %+.0f)\n",
		baseElo, float64(baseElo)+eloDiff, eloDiff)
	fmt.Printf("Avg NychieChess Latency: %.0f ms/move\n", avgLat)
}
