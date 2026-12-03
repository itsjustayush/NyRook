package chess

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"time"
)

type SelfPlaySample struct {
	PHidden      [1024]float32
	VHidden      [256]float32
	Action       int
	LegalActions []int
	Turn         float64 // +1.0 for White, -1.0 for Black
	ValuePred    float64
}

type RLUpdateMetrics struct {
	PolicyLoss float64 `json:"policy_loss"`
	ValueLoss  float64 `json:"value_loss"`
	TotalLoss  float64 `json:"total_loss"`
	Samples    int     `json:"samples"`
}

func (e *NychieChessEngine) ChooseMoveForSelfPlay(b *Board, temperature float64) (NychieEvalResult, *SelfPlaySample, error) {
	start := time.Now()
	legal := b.LegalMoves()
	if len(legal) == 0 {
		return NychieEvalResult{}, nil, fmt.Errorf("no legal moves available")
	}

	x := EncodeBoard(b)
	logits, val, pHidden, vHidden, err := e.ForwardWithHidden(&x)
	if err != nil {
		return NychieEvalResult{}, nil, err
	}

	actionMap := make(map[int][]Move)
	var actions []int
	for _, mv := range legal {
		act := mv.From*64 + mv.To
		if _, exists := actionMap[act]; !exists {
			actions = append(actions, act)
		}
		actionMap[act] = append(actionMap[act], mv)
	}

	temp := temperature
	if temp <= 0 {
		temp = 0.6
	}

	maxLogit := math.Inf(-1)
	scaled := make([]float64, len(actions))
	for i, act := range actions {
		v := float64(logits[act]) / temp
		scaled[i] = v
		if v > maxLogit {
			maxLogit = v
		}
	}

	probs := make([]float64, len(actions))
	var sumExp float64
	for i, v := range scaled {
		p := math.Exp(v - maxLogit)
		probs[i] = p
		sumExp += p
	}
	for i := range probs {
		probs[i] /= sumExp
	}

	pickMoveForAction := func(act int) Move {
		cands := actionMap[act]
		for _, c := range cands {
			if c.Promotion == Queen {
				return c
			}
		}
		return cands[0]
	}

	chosenIdx := 0
	if temperature > 0.05 {
		r := rand.Float64()
		var cum float64
		for i, p := range probs {
			cum += p
			if r <= cum {
				chosenIdx = i
				break
			}
		}
	} else {
		bestP := -1.0
		for i, p := range probs {
			if p > bestP {
				bestP = p
				chosenIdx = i
			}
		}
	}

	chosenAct := actions[chosenIdx]
	chosenMove := pickMoveForAction(chosenAct)

	type scored struct {
		uci  string
		prob float64
	}
	ranked := make([]scored, len(actions))
	for i, act := range actions {
		ranked[i] = scored{uci: pickMoveForAction(act).UCI, prob: probs[i]}
	}
	sort.Slice(ranked, func(i, j int) bool {
		return ranked[i].prob > ranked[j].prob
	})
	topN := 5
	if len(ranked) < topN {
		topN = len(ranked)
	}
	cands := make([]NychieMoveCandidate, topN)
	for i := 0; i < topN; i++ {
		cands[i] = NychieMoveCandidate{UCI: ranked[i].uci, Probability: ranked[i].prob}
	}

	turn := 1.0
	if b.SideToMove == Black {
		turn = -1.0
	}

	sample := &SelfPlaySample{
		PHidden:      pHidden,
		VHidden:      vHidden,
		Action:       chosenAct,
		LegalActions: actions,
		Turn:         turn,
		ValuePred:    val,
	}

	return NychieEvalResult{
		BestMove:   chosenMove.UCI,
		Value:      val,
		Candidates: cands,
		LatencyMs:  time.Since(start).Milliseconds(),
	}, sample, nil
}

// ReinforceUpdate performs on-device policy-gradient + value-MSE reinforcement learning
// on the policy and value output heads (pFC2 and vFC2), keeping memory overhead minimal.
func (e *NychieChessEngine) ReinforceUpdate(samples []SelfPlaySample, outcome float64, lr float64) (RLUpdateMetrics, error) {
	if len(samples) == 0 {
		return RLUpdateMetrics{}, nil
	}
	if lr <= 0 {
		lr = 0.0005
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(); err != nil {
		return RLUpdateMetrics{}, err
	}

	n := float64(len(samples))
	var sumPLoss, sumVLoss float64
	stepLR := float32(lr / n)
	const clip = float32(0.5)
	const decay = float32(1e-5)

	clipGrad := func(g float32) float32 {
		if g > clip {
			return clip
		}
		if g < -clip {
			return -clip
		}
		return g
	}

	for idx := range samples {
		s := &samples[idx]
		target := outcome * s.Turn
		adv := target - s.ValuePred
		if adv > 1.0 {
			adv = 1.0
		} else if adv < -1.0 {
			adv = -1.0
		}

		// Recompute legal policy logits from pHidden
		maxLogit := math.Inf(-1)
		logits := make([]float64, len(s.LegalActions))
		for i, act := range s.LegalActions {
			sum := e.pFC2B[act]
			wBase := act * 1024
			for j := 0; j < 1024; j++ {
				sum += s.PHidden[j] * e.pFC2W[wBase+j]
			}
			logits[i] = float64(sum)
			if logits[i] > maxLogit {
				maxLogit = logits[i]
			}
		}

		probs := make([]float64, len(s.LegalActions))
		var sumExp float64
		for i, z := range logits {
			p := math.Exp(z - maxLogit)
			probs[i] = p
			sumExp += p
		}
		chosenProb := 1e-8
		for i, act := range s.LegalActions {
			probs[i] /= sumExp
			if act == s.Action && probs[i] > chosenProb {
				chosenProb = probs[i]
			}
		}
		sumPLoss += -math.Log(chosenProb) * adv

		// Policy head SGD update on legal actions
		for i, act := range s.LegalActions {
			ind := 0.0
			if act == s.Action {
				ind = 1.0
			}
			gradZ := clipGrad(float32((probs[i] - ind) * adv))
			e.pFC2B[act] -= stepLR * gradZ
			wBase := act * 1024
			for j := 0; j < 1024; j++ {
				w := e.pFC2W[wBase+j]
				e.pFC2W[wBase+j] = w - stepLR*(gradZ*s.PHidden[j]+decay*w)
			}
		}

		// Value head recompute + MSE gradient
		vPre := e.vFC2B[0]
		for j := 0; j < 256; j++ {
			vPre += s.VHidden[j] * e.vFC2W[j]
		}
		v := math.Tanh(float64(vPre))
		diff := v - target
		sumVLoss += diff * diff
		gradU := clipGrad(float32(2.0 * diff * (1.0 - v*v)))
		e.vFC2B[0] -= stepLR * gradU
		for j := 0; j < 256; j++ {
			w := e.vFC2W[j]
			e.vFC2W[j] = w - stepLR*(gradU*s.VHidden[j]+decay*w)
		}
	}

	pLoss := sumPLoss / n
	vLoss := sumVLoss / n
	return RLUpdateMetrics{
		PolicyLoss: pLoss,
		ValueLoss:  vLoss,
		TotalLoss:  pLoss + vLoss,
		Samples:    len(samples),
	}, nil
}

func (e *NychieChessEngine) SaveWeights() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.loaded || e.modelPath == "" {
		return nil
	}
	tmpPath := e.modelPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	var hdr [12]byte
	copy(hdr[0:4], ncwMagic)
	binary.LittleEndian.PutUint32(hdr[4:8], ncwVersion)
	binary.LittleEndian.PutUint32(hdr[8:12], ncwTotalFloats)
	if _, err := f.Write(hdr[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	buf := make([]byte, 4096*4)
	writeSlice := func(s []float32) error {
		for i := 0; i < len(s); {
			n := len(s) - i
			if n > 4096 {
				n = 4096
			}
			for j := 0; j < n; j++ {
				binary.LittleEndian.PutUint32(buf[j*4:j*4+4], math.Float32bits(s[i+j]))
			}
			if _, err := f.Write(buf[:n*4]); err != nil {
				return err
			}
			i += n
		}
		return nil
	}

	slices := [][]float32{
		e.c0W, e.c0B, e.c1W, e.c1B, e.c2W, e.c2B, e.c3W, e.c3B,
		e.pConvW, e.pConvB, e.pFC1W, e.pFC1B, e.pFC2W, e.pFC2B,
		e.vConvW, e.vConvB, e.vFC1W, e.vFC1B, e.vFC2W, e.vFC2B,
	}
	for _, s := range slices {
		if err := writeSlice(s); err != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return err
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, e.modelPath)
}
