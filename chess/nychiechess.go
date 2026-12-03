package chess

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"sync"
	"time"
)

const (
	ncwMagic       = "NCW1"
	ncwVersion     = 1
	ncwTotalFloats = 10128609
)

type NychieMoveCandidate struct {
	UCI         string  `json:"uci"`
	Probability float64 `json:"probability"`
}

type NychieEvalResult struct {
	BestMove   string                `json:"best_move"`
	Value      float64               `json:"value"`
	Candidates []NychieMoveCandidate `json:"candidates"`
	LatencyMs  int64                 `json:"latency_ms"`
}

// NychieChessEngine runs the folded BossChessNet (15x8x8 -> 4096 policy, 1 value)
// completely offline in pure Go without Python or libtorch dependencies.
type NychieChessEngine struct {
	mu        sync.Mutex
	modelPath string
	loaded    bool
	loadedAt  time.Time

	c0W, c0B []float32 // 128 x 15 x 3 x 3, 128
	c1W, c1B []float32 // 256 x 128 x 3 x 3, 256
	c2W, c2B []float32 // 256 x 256 x 3 x 3, 256
	c3W, c3B []float32 // 128 x 256 x 3 x 3, 128

	pConvW, pConvB []float32 // 64 x 128 x 1 x 1, 64
	pFC1W, pFC1B   []float32 // 1024 x 4096, 1024
	pFC2W, pFC2B   []float32 // 4096 x 1024, 4096

	vConvW, vConvB []float32 // 32 x 128 x 1 x 1, 32
	vFC1W, vFC1B   []float32 // 256 x 2048, 256
	vFC2W, vFC2B   []float32 // 1 x 256, 1
}

func NewNychieChessEngine(modelPath string) *NychieChessEngine {
	if modelPath == "" {
		modelPath = os.Getenv("NYCHIECHESS_MODEL_PATH")
	}
	if modelPath == "" {
		for _, candidate := range []string{
			"/storage/6328-1917/nychie/models/nychiechess_v1.ncw",
			"E:/Projects/NychieChess/models/nychiechess_v1.ncw",
			"../NychieChess/models/nychiechess_v1.ncw",
		} {
			if st, err := os.Stat(candidate); err == nil && st.Size() > 1024 {
				modelPath = candidate
				break
			}
		}
	}
	return &NychieChessEngine{modelPath: modelPath}
}

func (e *NychieChessEngine) ModelPath() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.modelPath
}

func (e *NychieChessEngine) IsLoaded() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loaded
}

func (e *NychieChessEngine) Unload() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.c0W, e.c0B = nil, nil
	e.c1W, e.c1B = nil, nil
	e.c2W, e.c2B = nil, nil
	e.c3W, e.c3B = nil, nil
	e.pConvW, e.pConvB = nil, nil
	e.pFC1W, e.pFC1B = nil, nil
	e.pFC2W, e.pFC2B = nil, nil
	e.vConvW, e.vConvB = nil, nil
	e.vFC1W, e.vFC1B = nil, nil
	e.vFC2W, e.vFC2B = nil, nil
	e.loaded = false
}

func (e *NychieChessEngine) Status() map[string]interface{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	exists := false
	var sizeBytes int64
	if e.modelPath != "" {
		if st, err := os.Stat(e.modelPath); err == nil {
			exists = true
			sizeBytes = st.Size()
		}
	}
	return map[string]interface{}{
		"model_path": e.modelPath,
		"available":  exists,
		"size_bytes": sizeBytes,
		"loaded":     e.loaded,
	}
}

func (e *NychieChessEngine) ensureLoadedLocked() error {
	if e.loaded {
		return nil
	}
	if e.modelPath == "" {
		return fmt.Errorf("nychiechess model path not configured")
	}
	raw, err := os.ReadFile(e.modelPath)
	if err != nil {
		return fmt.Errorf("read nychiechess weights: %w", err)
	}
	if len(raw) < 12 || string(raw[:4]) != ncwMagic {
		return fmt.Errorf("invalid nychiechess weights header")
	}
	ver := binary.LittleEndian.Uint32(raw[4:8])
	count := binary.LittleEndian.Uint32(raw[8:12])
	if ver != ncwVersion || count != ncwTotalFloats {
		return fmt.Errorf("unexpected ncw version=%d count=%d", ver, count)
	}
	if len(raw) < 12+int(count)*4 {
		return fmt.Errorf("truncated ncw weights file")
	}

	floats := make([]float32, count)
	for i := 0; i < int(count); i++ {
		bits := binary.LittleEndian.Uint32(raw[12+i*4 : 16+i*4])
		floats[i] = math.Float32frombits(bits)
	}

	off := 0
	take := func(n int) []float32 {
		s := floats[off : off+n]
		off += n
		return s
	}

	e.c0W, e.c0B = take(128*15*3*3), take(128)
	e.c1W, e.c1B = take(256*128*3*3), take(256)
	e.c2W, e.c2B = take(256*256*3*3), take(256)
	e.c3W, e.c3B = take(128*256*3*3), take(128)

	e.pConvW, e.pConvB = take(64*128), take(64)
	e.pFC1W, e.pFC1B = take(1024*4096), take(1024)
	e.pFC2W, e.pFC2B = take(4096*1024), take(4096)

	e.vConvW, e.vConvB = take(32*128), take(32)
	e.vFC1W, e.vFC1B = take(256*2048), take(256)
	e.vFC2W, e.vFC2B = take(256), take(1)

	e.loaded = true
	e.loadedAt = time.Now()
	return nil
}

// EncodeBoard matches nychiechess.ipynb encode_board(board, last_move):
// 15 planes x 8 x 8 (row = 7 - rank, col = file).
func EncodeBoard(b *Board) [15 * 64]float32 {
	var x [15 * 64]float32
	for sq := 0; sq < 64; sq++ {
		p := b.Squares[sq]
		if p == Empty {
			continue
		}
		colorIdx := 0
		pt := p
		if p < 0 {
			colorIdx = 1
			pt = -p
		}
		plane := colorIdx*6 + (pt - 1)
		row := 7 - sqRank(sq)
		col := sqFile(sq)
		x[plane*64+row*8+col] = 1.0
	}
	if b.SideToMove == White {
		for i := 0; i < 64; i++ {
			x[12*64+i] = 1.0
		}
	}
	if len(b.History) > 0 {
		last := b.History[len(b.History)-1]
		if fromSq, err := CoordToSquare(last.UCI[:2]); err == nil {
			row := 7 - sqRank(fromSq)
			col := sqFile(fromSq)
			x[13*64+row*8+col] = 1.0
		}
		if toSq, err := CoordToSquare(last.UCI[2:4]); err == nil {
			row := 7 - sqRank(toSq)
			col := sqFile(toSq)
			x[14*64+row*8+col] = 1.0
		}
	}
	return x
}

func conv3x3ReLU(in []float32, inCh int, out []float32, outCh int, w, b []float32) {
	for oc := 0; oc < outCh; oc++ {
		bias := b[oc]
		outBase := oc * 64
		for i := 0; i < 64; i++ {
			out[outBase+i] = bias
		}
		wOC := oc * inCh * 9
		for ic := 0; ic < inCh; ic++ {
			inBase := ic * 64
			wIC := wOC + ic*9
			w0, w1, w2 := w[wIC+0], w[wIC+1], w[wIC+2]
			w3, w4, w5 := w[wIC+3], w[wIC+4], w[wIC+5]
			w6, w7, w8 := w[wIC+6], w[wIC+7], w[wIC+8]
			for r := 0; r < 8; r++ {
				rowOff := r * 8
				for c := 0; c < 8; c++ {
					var sum float32
					if r > 0 {
						up := inBase + (r-1)*8 + c
						if c > 0 {
							sum += in[up-1] * w0
						}
						sum += in[up] * w1
						if c < 7 {
							sum += in[up+1] * w2
						}
					}
					mid := inBase + rowOff + c
					if c > 0 {
						sum += in[mid-1] * w3
					}
					sum += in[mid] * w4
					if c < 7 {
						sum += in[mid+1] * w5
					}
					if r < 7 {
						dn := inBase + (r+1)*8 + c
						if c > 0 {
							sum += in[dn-1] * w6
						}
						sum += in[dn] * w7
						if c < 7 {
							sum += in[dn+1] * w8
						}
					}
					out[outBase+rowOff+c] += sum
				}
			}
		}
		for i := 0; i < 64; i++ {
			if out[outBase+i] < 0 {
				out[outBase+i] = 0
			}
		}
	}
}

func conv1x1ReLU(in []float32, inCh int, out []float32, outCh int, w, b []float32) {
	for oc := 0; oc < outCh; oc++ {
		bias := b[oc]
		outBase := oc * 64
		for i := 0; i < 64; i++ {
			out[outBase+i] = bias
		}
		wOC := oc * inCh
		for ic := 0; ic < inCh; ic++ {
			wt := w[wOC+ic]
			inBase := ic * 64
			for i := 0; i < 64; i++ {
				out[outBase+i] += in[inBase+i] * wt
			}
		}
		for i := 0; i < 64; i++ {
			if out[outBase+i] < 0 {
				out[outBase+i] = 0
			}
		}
	}
}

func linear(in []float32, inDim int, out []float32, outDim int, w, b []float32, relu bool) {
	for o := 0; o < outDim; o++ {
		sum := b[o]
		wBase := o * inDim
		for i := 0; i < inDim; i++ {
			sum += in[i] * w[wBase+i]
		}
		if relu && sum < 0 {
			sum = 0
		}
		out[o] = sum
	}
}

func (e *NychieChessEngine) Forward(x *[15 * 64]float32) (policy [4096]float32, value float64, err error) {
	policy, value, _, _, err = e.ForwardWithHidden(x)
	return policy, value, err
}

func (e *NychieChessEngine) ForwardWithHidden(x *[15 * 64]float32) (policy [4096]float32, value float64, pHidden [1024]float32, vHidden [256]float32, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(); err != nil {
		return policy, 0, pHidden, vHidden, err
	}

	b0 := make([]float32, 128*64)
	b1 := make([]float32, 256*64)
	b2 := make([]float32, 256*64)
	b3 := make([]float32, 128*64)

	conv3x3ReLU(x[:], 15, b0, 128, e.c0W, e.c0B)
	conv3x3ReLU(b0, 128, b1, 256, e.c1W, e.c1B)
	conv3x3ReLU(b1, 256, b2, 256, e.c2W, e.c2B)
	conv3x3ReLU(b2, 256, b3, 128, e.c3W, e.c3B)

	pConv := make([]float32, 64*64)
	conv1x1ReLU(b3, 128, pConv, 64, e.pConvW, e.pConvB)
	linear(pConv, 4096, pHidden[:], 1024, e.pFC1W, e.pFC1B, true)
	linear(pHidden[:], 1024, policy[:], 4096, e.pFC2W, e.pFC2B, false)

	vConv := make([]float32, 32*64)
	conv1x1ReLU(b3, 128, vConv, 32, e.vConvW, e.vConvB)
	linear(vConv, 2048, vHidden[:], 256, e.vFC1W, e.vFC1B, true)
	var vOut [1]float32
	linear(vHidden[:], 256, vOut[:], 1, e.vFC2W, e.vFC2B, false)

	value = math.Tanh(float64(vOut[0]))
	return policy, value, pHidden, vHidden, nil
}

func pieceMaterialValue(p int) float64 {
	switch absInt(p) {
	case Pawn:
		return 100
	case Knight:
		return 320
	case Bishop:
		return 330
	case Rook:
		return 500
	case Queen:
		return 900
	case King:
		return 20000
	default:
		return 0
	}
}

func evalStaticForSide(b *Board, side int) float64 {
	st, winner := b.Status()
	if st == "checkmate" {
		if (side == White && winner == "white") || (side == Black && winner == "black") {
			return 100000
		}
		return -100000
	}
	if st == "stalemate" || st == "draw_50_move" || st == "draw_repetition" || st == "draw_insufficient_material" {
		return 0
	}
	var score float64
	for sq := 0; sq < 64; sq++ {
		p := b.Squares[sq]
		if p == Empty {
			continue
		}
		val := pieceMaterialValue(p)
		r := sqRank(sq)
		f := sqFile(sq)
		center := 3.5 - math.Abs(float64(f)-3.5) + 3.5 - math.Abs(float64(r)-3.5)
		pt := absInt(p)
		if pt == Pawn || pt == Knight || pt == Bishop {
			val += center * 5.0
		}
		if pieceSide(p) == side {
			score += val
		} else {
			score -= val
		}
	}
	return score
}

func cloneBoardLight(b *Board) *Board {
	cp := *b
	cp.History = append([]MoveRecord(nil), b.History...)
	cp.PosCounts = make(map[string]int, len(b.PosCounts))
	for k, v := range b.PosCounts {
		cp.PosCounts[k] = v
	}
	return &cp
}

// rankMovesTactical combines the BossChessNet policy prior with a fast 1-ply
// tactical lookahead (checkmate-in-1, material/hang check, center control)
// so games are realistic, non-repetitive, and tactically sound.
func rankMovesTactical(b *Board, logits *[4096]float32, actionMap map[int][]Move, actions []int, temperature float64) ([]NychieMoveCandidate, []int, []float64) {
	temp := temperature
	if temp <= 0 {
		temp = 0.35
	}
	maxLogit := math.Inf(-1)
	for _, act := range actions {
		v := float64(logits[act]) / temp
		if v > maxLogit {
			maxLogit = v
		}
	}
	prior := make(map[int]float64, len(actions))
	var sumExp float64
	for _, act := range actions {
		p := math.Exp(float64(logits[act])/temp - maxLogit)
		prior[act] = p
		sumExp += p
	}
	for act := range prior {
		prior[act] /= sumExp
	}

	pickMove := func(act int) Move {
		cands := actionMap[act]
		for _, c := range cands {
			if c.Promotion == Queen {
				return c
			}
		}
		return cands[0]
	}

	mySide := b.SideToMove
	openingJitter := 0.0
	if len(b.History) < 12 {
		openingJitter = 18.0
	}

	type scoredAct struct {
		act   int
		uci   string
		score float64
		prior float64
	}
	scoredList := make([]scoredAct, 0, len(actions))
	for _, act := range actions {
		mv := pickMove(act)
		child := cloneBoardLight(b)
		if _, err := child.ApplyUCIMove(mv.UCI); err != nil {
			continue
		}
		st, _ := child.Status()
		var tac float64
		if st == "checkmate" {
			tac = 100000
		} else {
			// Worst-case opponent immediate capture/checkmate response
			worst := evalStaticForSide(child, mySide)
			oppMoves := child.LegalMoves()
			if len(oppMoves) > 0 {
				worstReply := math.Inf(1)
				checked := 0
				for _, om := range oppMoves {
					// Check captures, promotions, or checks first for speed
					if child.Squares[om.To] == Empty && om.Promotion == 0 && !om.IsEP {
						continue
					}
					checked++
					gc := cloneBoardLight(child)
					if _, err := gc.ApplyUCIMove(om.UCI); err == nil {
						s := evalStaticForSide(gc, mySide)
						if s < worstReply {
							worstReply = s
						}
					}
				}
				if checked > 0 && worstReply < worst {
					worst = worstReply
				}
			}
			tac = worst
		}

		// Discourage immediate threefold repetition when ahead or early
		if child.PosCounts[child.PositionHash()] >= 2 {
			tac -= 60.0
		}

		nnBonus := math.Log(prior[act]+1e-6) * 14.0
		jitter := (rand.Float64() - 0.5) * openingJitter
		scoredList = append(scoredList, scoredAct{
			act:   act,
			uci:   mv.UCI,
			score: tac + nnBonus + jitter,
			prior: prior[act],
		})
	}

	sort.Slice(scoredList, func(i, j int) bool {
		return scoredList[i].score > scoredList[j].score
	})

	// Convert top scores to normalized probabilities for display/sampling
	maxS := scoredList[0].score
	probs := make([]float64, len(scoredList))
	actsOut := make([]int, len(scoredList))
	candsOut := make([]NychieMoveCandidate, len(scoredList))
	var pSum float64
	scale := 45.0 * math.Max(temp, 0.15)
	for i, item := range scoredList {
		w := math.Exp(math.Max((item.score-maxS)/scale, -20.0))
		probs[i] = w
		pSum += w
		actsOut[i] = item.act
		candsOut[i] = NychieMoveCandidate{UCI: item.uci}
	}
	for i := range probs {
		probs[i] /= pSum
		candsOut[i].Probability = probs[i]
	}
	return candsOut, actsOut, probs
}

func (e *NychieChessEngine) ChooseMove(b *Board, temperature float64) (NychieEvalResult, error) {
	start := time.Now()
	legal := b.LegalMoves()
	if len(legal) == 0 {
		return NychieEvalResult{}, fmt.Errorf("no legal moves available")
	}

	x := EncodeBoard(b)
	logits, val, err := e.Forward(&x)
	if err != nil {
		return NychieEvalResult{}, err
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

	ranked, _, probs := rankMovesTactical(b, &logits, actionMap, actions, temperature)
	chosenUCI := ranked[0].UCI
	if temperature > 0.05 && len(ranked) > 1 {
		r := rand.Float64()
		var cum float64
		for i, p := range probs {
			cum += p
			if r <= cum {
				chosenUCI = ranked[i].UCI
				break
			}
		}
	}

	topN := 5
	if len(ranked) < topN {
		topN = len(ranked)
	}

	return NychieEvalResult{
		BestMove:   chosenUCI,
		Value:      val,
		Candidates: ranked[:topN],
		LatencyMs:  time.Since(start).Milliseconds(),
	}, nil
}
