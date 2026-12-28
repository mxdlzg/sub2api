package service

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"

	"github.com/klauspost/compress/s2"
)

// An idle connection may keep several generations of request buffers alive
// through subslices. Store the exact JSON bytes (including number spelling)
// without parsing them, and leave small or poorly compressible histories alone.
type idleWSReplay struct {
	chunks    [][]byte
	remaining int
	lengths   []int
}

// Keep each S2 block separately. Growing a single buffer would temporarily
// hold both allocations and retain unused capacity across the idle period.
func (p *idleWSReplay) Write(block []byte) (int, error) {
	if len(block) > p.remaining {
		return 0, io.ErrShortWrite
	}
	if len(block) > 0 {
		p.chunks = append(p.chunks, bytes.Clone(block))
		p.remaining -= len(block)
	}
	return len(block), nil
}

func parkWSReplay(history *[]json.RawMessage) *idleWSReplay {
	items := *history
	total := 0
	for _, item := range items {
		total += len(item)
	}
	if total < 1<<20 || total > 32<<20 {
		return nil
	}
	// Only retain a snapshot when it saves at least a quarter of the raw bytes.
	packed := &idleWSReplay{remaining: total*3/4 - 8*len(items)}
	w := s2.NewWriter(packed, s2.WriterConcurrency(1), s2.WriterBlockSize(256<<10))
	for _, item := range items {
		if _, err := w.Write(item); err != nil {
			_ = w.Close()
			return nil
		}
	}
	if err := w.Close(); err != nil {
		return nil
	}
	lengths := make([]int, len(items))
	for i, item := range items {
		lengths[i] = len(item)
	}
	*history = nil
	packed.lengths = lengths
	return packed
}

func (p *idleWSReplay) unpack() ([]json.RawMessage, error) {
	blocks := make([]io.Reader, len(p.chunks))
	for i, chunk := range p.chunks {
		blocks[i] = bytes.NewReader(chunk)
	}
	r := s2.NewReader(io.MultiReader(blocks...))
	items := make([]json.RawMessage, len(p.lengths))
	for i, n := range p.lengths {
		items[i] = make([]byte, n)
		if _, err := io.ReadFull(r, items[i]); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// OpenAIWSRetrySnapshot owns the immutable retry frame for one proxy attempt.
type OpenAIWSRetrySnapshot struct {
	mu        sync.Mutex
	frame     []byte
	packed    *idleWSReplay
	attempted bool
}

func NewOpenAIWSRetrySnapshot(frame []byte) *OpenAIWSRetrySnapshot {
	return &OpenAIWSRetrySnapshot{frame: frame}
}

func (h *OpenAIWSIngressHooks) parkRetrySnapshot() {
	if h == nil || h.RetrySnapshot == nil {
		return
	}
	s := h.RetrySnapshot
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempted {
		return
	}
	s.attempted = true
	items := []json.RawMessage{s.frame}
	if s.packed = parkWSReplay(&items); s.packed != nil {
		s.frame = nil
	}
}

func (s *OpenAIWSRetrySnapshot) Restore() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.packed == nil {
		return s.frame, nil
	}
	restored, err := s.packed.unpack()
	if err != nil {
		return nil, err
	}
	return restored[0], nil
}
