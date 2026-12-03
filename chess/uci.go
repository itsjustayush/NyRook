package chess

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type AnalysisInfo struct {
	Depth    int      `json:"depth"`
	SelDepth int      `json:"seldepth"`
	ScoreCP  *int     `json:"score_cp,omitempty"`
	Mate     *int     `json:"mate,omitempty"`
	Nodes    int64    `json:"nodes"`
	NPS      int64    `json:"nps"`
	TimeMs   int64    `json:"time_ms"`
	BestMove string   `json:"best_move,omitempty"`
	PV       []string `json:"pv,omitempty"`
	FEN      string   `json:"fen"`
}

type EngineStatus struct {
	Available   bool   `json:"available"`
	BinaryPath  string `json:"binary_path"`
	Running     bool   `json:"running"`
	PID         int    `json:"pid,omitempty"`
	Threads     int    `json:"threads"`
	HashMB      int    `json:"hash_mb"`
	IdleTimeout int    `json:"idle_timeout_secs"`
}

type StockfishSupervisor struct {
	mu          sync.Mutex
	binPath     string
	threads     int
	hashMB      int
	idleTimeout time.Duration
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	linesCh     chan string
	lastUsed    time.Time
	stopReaper  chan struct{}
}

func DetectStockfishBinary() string {
	candidates := []string{
		strings.TrimSpace(os.Getenv("NYCHIE_STOCKFISH_PATH")),
		"/data/data/com.termux/files/home/nychie/bin/stockfish",
		"/data/data/com.termux/files/usr/bin/stockfish",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("stockfish"); err == nil {
		return p
	}
	return ""
}

func NewStockfishSupervisor(binPath string, threads, hashMB int, idleTimeout time.Duration) *StockfishSupervisor {
	if binPath == "" {
		binPath = DetectStockfishBinary()
	}
	if threads <= 0 {
		threads = 1
	}
	if hashMB <= 0 {
		hashMB = 8
	}
	if idleTimeout <= 0 {
		idleTimeout = 90 * time.Second
	}
	s := &StockfishSupervisor{
		binPath:     binPath,
		threads:     threads,
		hashMB:      hashMB,
		idleTimeout: idleTimeout,
		stopReaper:  make(chan struct{}),
	}
	go s.reaperLoop()
	return s
}

func (s *StockfishSupervisor) reaperLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.mu.Lock()
			if s.cmd != nil && time.Since(s.lastUsed) > s.idleTimeout {
				s.shutdownLocked()
			}
			s.mu.Unlock()
		case <-s.stopReaper:
			return
		}
	}
}

func (s *StockfishSupervisor) Status() EngineStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid := 0
	running := s.cmd != nil && s.cmd.Process != nil
	if running {
		pid = s.cmd.Process.Pid
	}
	return EngineStatus{
		Available:   s.binPath != "",
		BinaryPath:  s.binPath,
		Running:     running,
		PID:         pid,
		Threads:     s.threads,
		HashMB:      s.hashMB,
		IdleTimeout: int(s.idleTimeout.Seconds()),
	}
}

func (s *StockfishSupervisor) ensureStartedLocked() error {
	if s.cmd != nil && s.cmd.Process != nil {
		s.lastUsed = time.Now()
		return nil
	}
	if s.binPath == "" {
		s.binPath = DetectStockfishBinary()
	}
	if s.binPath == "" {
		return fmt.Errorf("stockfish binary not found on host")
	}

	cmd := exec.Command(s.binPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start stockfish: %w", err)
	}

	linesCh := make(chan string, 128)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			linesCh <- scanner.Text()
		}
		close(linesCh)
	}()

	s.cmd = cmd
	s.stdin = stdin
	s.linesCh = linesCh
	s.lastUsed = time.Now()

	// Configure conservative hardware bounds for 1 GB RAM Lenovo Tab 7
	s.sendLocked("uci")
	if err := s.waitForTokenLocked("uciok", 10*time.Second); err != nil {
		s.shutdownLocked()
		return err
	}
	s.sendLocked(fmt.Sprintf("setoption name Threads value %d", s.threads))
	s.sendLocked(fmt.Sprintf("setoption name Hash value %d", s.hashMB))
	s.sendLocked("setoption name MultiPV value 1")
	s.sendLocked("isready")
	if err := s.waitForTokenLocked("readyok", 10*time.Second); err != nil {
		s.shutdownLocked()
		return err
	}
	return nil
}

func (s *StockfishSupervisor) sendLocked(cmd string) {
	if s.stdin != nil {
		_, _ = io.WriteString(s.stdin, cmd+"\n")
	}
}

func (s *StockfishSupervisor) waitForTokenLocked(token string, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-s.linesCh:
			if !ok {
				return fmt.Errorf("stockfish stdout closed while waiting for %s", token)
			}
			if strings.TrimSpace(line) == token {
				return nil
			}
		case <-timer.C:
			return fmt.Errorf("timeout waiting for %s", token)
		}
	}
}

func (s *StockfishSupervisor) StopEngine() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shutdownLocked()
}

func (s *StockfishSupervisor) shutdownLocked() {
	if s.stdin != nil {
		_, _ = io.WriteString(s.stdin, "quit\n")
		_ = s.stdin.Close()
		s.stdin = nil
	}
	if s.cmd != nil && s.cmd.Process != nil {
		done := make(chan error, 1)
		go func(c *exec.Cmd) { done <- c.Wait() }(s.cmd)
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			_ = s.cmd.Process.Kill()
			<-done
		}
		s.cmd = nil
	}
}

func ParseUCIInfoLine(line, fen string) (AnalysisInfo, bool) {
	fields := strings.Fields(line)
	if len(fields) < 4 || fields[0] != "info" {
		return AnalysisInfo{}, false
	}
	info := AnalysisInfo{FEN: fen}
	hasDepth := false
	for i := 1; i < len(fields); i++ {
		switch fields[i] {
		case "depth":
			if i+1 < len(fields) {
				info.Depth, _ = strconv.Atoi(fields[i+1])
				hasDepth = true
				i++
			}
		case "seldepth":
			if i+1 < len(fields) {
				info.SelDepth, _ = strconv.Atoi(fields[i+1])
				i++
			}
		case "nodes":
			if i+1 < len(fields) {
				info.Nodes, _ = strconv.ParseInt(fields[i+1], 10, 64)
				i++
			}
		case "nps":
			if i+1 < len(fields) {
				info.NPS, _ = strconv.ParseInt(fields[i+1], 10, 64)
				i++
			}
		case "time":
			if i+1 < len(fields) {
				info.TimeMs, _ = strconv.ParseInt(fields[i+1], 10, 64)
				i++
			}
		case "score":
			if i+2 < len(fields) {
				val, err := strconv.Atoi(fields[i+2])
				if err == nil {
					if fields[i+1] == "cp" {
						v := val
						info.ScoreCP = &v
					} else if fields[i+1] == "mate" {
						v := val
						info.Mate = &v
					}
				}
				i += 2
			}
		case "pv":
			if i+1 < len(fields) {
				pv := fields[i+1:]
				if len(pv) > 8 {
					pv = pv[:8]
				}
				info.PV = pv
				info.BestMove = pv[0]
			}
			i = len(fields)
		}
	}
	return info, hasDepth && (info.ScoreCP != nil || info.Mate != nil || info.BestMove != "")
}

func (s *StockfishSupervisor) Analyze(ctx context.Context, fen string, moveTimeMs int, onInfo func(AnalysisInfo)) (AnalysisInfo, error) {
	if moveTimeMs <= 0 {
		moveTimeMs = 600
	}
	if moveTimeMs > 5000 {
		moveTimeMs = 5000
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.ensureStartedLocked(); err != nil {
		return AnalysisInfo{}, err
	}
	s.lastUsed = time.Now()

	s.sendLocked("position fen " + fen)
	s.sendLocked(fmt.Sprintf("go movetime %d", moveTimeMs))

	var lastInfo AnalysisInfo
	lastInfo.FEN = fen

	timeout := time.Duration(moveTimeMs)*time.Millisecond + 6*time.Second
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			s.sendLocked("stop")
			return lastInfo, ctx.Err()
		case <-timer.C:
			s.sendLocked("stop")
			s.shutdownLocked()
			return lastInfo, fmt.Errorf("stockfish analysis timed out")
		case line, ok := <-s.linesCh:
			if !ok {
				s.cmd = nil
				return lastInfo, fmt.Errorf("stockfish process exited unexpectedly")
			}
			if strings.HasPrefix(line, "info ") {
				if parsed, valid := ParseUCIInfoLine(line, fen); valid {
					lastInfo = parsed
					if onInfo != nil {
						onInfo(parsed)
					}
				}
			} else if strings.HasPrefix(line, "bestmove ") {
				parts := strings.Fields(line)
				if len(parts) >= 2 && parts[1] != "(none)" {
					lastInfo.BestMove = parts[1]
				}
				s.lastUsed = time.Now()
				return lastInfo, nil
			}
		}
	}
}
