package service

import (
	"bytes"
	"context"
	"encoding/json"
	coderws "github.com/coder/websocket"
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParkWSReplay(t *testing.T) {
	large := bytes.Repeat([]byte("hello "), 200000)
	body := append([]byte(`{"input":[{"role":"user","content":"`), large...)
	body = append(body, []byte(`"}, {"n":1.00,"text":"雪"},null]}`)...)
	items, exists, err := openAIWSExtractNormalizedInputSequence(body)
	require.NoError(t, err)
	require.True(t, exists)
	expected := bytes.Clone(body)
	parked := parkWSReplay(&items)
	require.NotNil(t, parked)
	require.Nil(t, items)
	clear(body)
	restored, err := parked.unpack()
	require.NoError(t, err)
	original, _, err := openAIWSExtractNormalizedInputSequence(expected)
	require.NoError(t, err)
	require.Equal(t, original, restored)
	delta := []byte(`{"previous_response_id":"resp_test","input":[{"role":"user","content":"next"}]}`)
	replay, exists, err := buildOpenAIWSReplayInputSequence(restored, true, delta, true)
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, original, replay[:len(original)])
	require.Len(t, replay, len(original)+1)
	parked.chunks = parked.chunks[:len(parked.chunks)/2]
	_, err = parked.unpack()
	require.Error(t, err)
}

func TestParkWSReplayFallback(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	random := make([]byte, 1<<20)
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	for _, body := range [][]byte{[]byte("small"), random} {
		items := []json.RawMessage{body}
		require.Nil(t, parkWSReplay(&items))
		require.Same(t, &body[0], &items[0][0])
	}
}

func TestOpenAIWSRetrySnapshot(t *testing.T) {
	for _, size := range []int{32, 2 << 20} {
		frame := bytes.Repeat([]byte("a"), size)
		snapshot := NewOpenAIWSRetrySnapshot(frame)
		before, err := snapshot.Restore()
		require.NoError(t, err)
		require.Same(t, &frame[0], &before[0])
		hooks := &OpenAIWSIngressHooks{RetrySnapshot: snapshot}
		hooks.parkRetrySnapshot()
		require.Equal(t, size >= 1<<20, snapshot.packed != nil)
		restored, err := snapshot.Restore()
		require.NoError(t, err)
		require.Equal(t, frame, restored)
	}
}

func TestWSIdleCompressionTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &openAIWSClientReader{conn: &coderws.Conn{}, resultCh: make(chan openAIWSClientReadResult, 1), done: make(chan struct{})}
		completed := make(chan error, 1)
		history := []json.RawMessage{bytes.Repeat([]byte("x"), 2<<20)}
		var packed *idleWSReplay
		calls := 0
		wait := func(start chan struct{}, active func() bool) {
			go func() {
				_, _, err := r.readMessageWithIdle(context.Background(), 300*time.Second, coderws.StatusNormalClosure, "", start, active, func() {
					calls++
					packed = parkWSReplay(&history)
				})
				completed <- err
			}()
			synctest.Wait()
		}
		// A fast follow-up must stop the previous delay and keep the same data.
		wait(nil, nil)
		time.Sleep(9 * time.Second)
		r.resultCh <- openAIWSClientReadResult{}
		require.NoError(t, <-completed)
		require.Zero(t, calls)
		start := make(chan struct{})
		active := false
		wait(start, func() bool { return active })
		time.Sleep(20 * time.Second)
		require.Zero(t, calls)
		active = true
		start <- struct{}{}
		synctest.Wait()
		time.Sleep(10*time.Second - time.Nanosecond)
		require.Zero(t, calls)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal(t, 1, calls)
		require.Nil(t, history)
		require.NotNil(t, packed)
		time.Sleep(11 * time.Second)
		r.resultCh <- openAIWSClientReadResult{}
		require.NoError(t, <-completed)
		require.Equal(t, 1, calls)
		restored, err := packed.unpack()
		require.NoError(t, err)
		require.Equal(t, bytes.Repeat([]byte("x"), 2<<20), []byte(restored[0]))
		wait(nil, nil)
		close(r.done)
		require.Error(t, <-completed)
		time.Sleep(20 * time.Second)
		require.Equal(t, 1, calls)
	})
}
