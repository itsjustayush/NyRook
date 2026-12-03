package chess

import (
	"os"
	"testing"
)

func TestNychieChessInference(t *testing.T) {
	modelPath := "E:/Projects/NychieChess/models/nychiechess_v1.ncw"
	if _, err := os.Stat(modelPath); err != nil {
		t.Skipf("model weights not found at %s", modelPath)
	}
	eng := NewNychieChessEngine(modelPath)
	b := NewStartBoard()
	res, err := eng.ChooseMove(b, 0.0)
	if err != nil {
		t.Fatalf("ChooseMove failed: %v", err)
	}
	if res.BestMove == "" {
		t.Fatalf("expected non-empty BestMove")
	}
	if res.Value < -1.0 || res.Value > 1.0 {
		t.Fatalf("value out of [-1, 1]: %v", res.Value)
	}
	if _, err := b.ApplyUCIMove(res.BestMove); err != nil {
		t.Fatalf("chosen move %s is not legal: %v", res.BestMove, err)
	}
	t.Logf("BestMove=%s Value=%.4f Latency=%dms Top=%+v", res.BestMove, res.Value, res.LatencyMs, res.Candidates)

	// Verify Self-Play + RL update
	res2, sample, err := eng.ChooseMoveForSelfPlay(b, 0.7)
	if err != nil || sample == nil || res2.BestMove == "" {
		t.Fatalf("ChooseMoveForSelfPlay failed: %v", err)
	}
	metrics, err := eng.ReinforceUpdate([]SelfPlaySample{*sample}, 1.0, 0.0005)
	if err != nil {
		t.Fatalf("ReinforceUpdate failed: %v", err)
	}
	t.Logf("RLMetrics=%+v", metrics)
}
