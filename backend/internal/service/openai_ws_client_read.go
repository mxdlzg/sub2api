package service

import (
	"context"
	"errors"
	"sync"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

const openAIWSClientReaderContextKey = "openai_ws_client_reader"

type openAIWSClientReadResult struct {
	messageType coderws.MessageType
	payload     []byte
	err         error
}

// openAIWSClientReader keeps a single coder/websocket Read goroutine active for
// the lifetime of a client ingress connection. coder/websocket only consumes
// control frames (Ping -> Pong, Close) while a Read call is in flight; without
// a persistent reader, long silent upstream turns cause clients with keepalive
// ping/pong timeouts to disconnect mid-reply.
//
// Storing the reader on the request gin.Context allows failover attempts that
// reuse the same clientConn across ctx_pool, http_bridge, and passthrough to
// share the single reader without starting concurrent Read calls.
type openAIWSClientReader struct {
	conn     *coderws.Conn
	reqCh    chan struct{}
	resultCh chan openAIWSClientReadResult
	stopCh   chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

func newOpenAIWSClientReader(conn *coderws.Conn) *openAIWSClientReader {
	r := &openAIWSClientReader{
		conn:     conn,
		reqCh:    make(chan struct{}, 1),
		resultCh: make(chan openAIWSClientReadResult, 1),
		stopCh:   make(chan struct{}),
		done:     make(chan struct{}),
	}
	r.reqCh <- struct{}{}
	go r.run()
	return r
}

func (r *openAIWSClientReader) run() {
	defer close(r.done)
	for {
		select {
		case <-r.stopCh:
			return
		case <-r.reqCh:
		}
		messageType, payload, err := r.conn.Read(context.Background())
		select {
		case r.resultCh <- openAIWSClientReadResult{
			messageType: messageType,
			payload:     payload,
			err:         err,
		}:
		case <-r.stopCh:
			return
		}
		if err != nil {
			return
		}
	}
}

func (r *openAIWSClientReader) requestNextRead() {
	select {
	case r.reqCh <- struct{}{}:
	case <-r.stopCh:
	case <-r.done:
	default:
	}
}

// StartOpenAIWSClientReader ensures a persistent background reader is attached
// to (c, conn) so client Ping/Close control frames are processed immediately
// while scheduling, slot waiting, or upstream inference is in progress.
func StartOpenAIWSClientReader(c *gin.Context, conn *coderws.Conn) {
	_ = getOrStartOpenAIWSClientReader(c, conn)
}

func getOrStartOpenAIWSClientReader(c *gin.Context, conn *coderws.Conn) *openAIWSClientReader {
	if conn == nil {
		return nil
	}
	if c != nil {
		if existing, ok := c.Get(openAIWSClientReaderContextKey); ok {
			if reader, ok := existing.(*openAIWSClientReader); ok && reader != nil && reader.conn == conn {
				return reader
			}
		}
	}
	reader := newOpenAIWSClientReader(conn)
	if c != nil {
		c.Set(openAIWSClientReaderContextKey, reader)
	}
	return reader
}

func (r *openAIWSClientReader) ReadMessage(
	controlCtx context.Context,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
	timeoutStart <-chan struct{},
	timeoutActive func() bool,
) (coderws.MessageType, []byte, error) {
	return r.readMessageWithIdle(controlCtx, timeout, timeoutStatus, timeoutReason, timeoutStart, timeoutActive, nil)
}

const wsIdleCompressionDelay = 10 * time.Second

func (r *openAIWSClientReader) readMessageWithIdle(
	controlCtx context.Context, timeout time.Duration, timeoutStatus coderws.StatusCode,
	timeoutReason string, timeoutStart <-chan struct{}, timeoutActive func() bool, onIdle func(),
) (coderws.MessageType, []byte, error) {
	if r == nil || r.conn == nil {
		return 0, nil, errors.New("openai websocket client connection is nil")
	}
	if controlCtx == nil {
		controlCtx = context.Background()
	}

	closeAndJoin := func(status coderws.StatusCode, reason string, cause error) (coderws.MessageType, []byte, error) {
		_ = r.conn.Close(status, reason)
		_ = r.conn.CloseNow()
		r.stopOnce.Do(func() { close(r.stopCh) })
		<-r.done
		return 0, nil, NewOpenAIWSClientCloseError(status, reason, cause)
	}
	closeForControlCancel := func() (coderws.MessageType, []byte, error) {
		cause := context.Cause(controlCtx)
		if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
			return closeAndJoin(
				coderws.StatusTryAgainLater,
				"websocket ingress capacity lease lost; please reconnect",
				cause,
			)
		}
		return closeAndJoin(coderws.StatusGoingAway, "websocket request canceled", cause)
	}

	// Prioritize an already-canceled control context over a buffered message so
	// lease loss or preemption never begins another turn.
	select {
	case <-controlCtx.Done():
		return closeForControlCancel()
	default:
	}

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	startTimeout := func() {
		if timeoutActive != nil && !timeoutActive() {
			return
		}
		if onIdle != nil && (timeout <= 0 || timeout > wsIdleCompressionDelay) {
			if idleTimer == nil {
				idleTimer = time.NewTimer(wsIdleCompressionDelay)
			} else {
				idleTimer.Reset(wsIdleCompressionDelay)
			}
			idleCh = idleTimer.C
		}
		if timeout <= 0 {
			return
		}
		if timer == nil {
			timer = time.NewTimer(timeout)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
		}
		timeoutCh = timer.C
	}
	startTimeout()
	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
		if timer != nil {
			timer.Stop()
		}
	}()

	consumeResult := func(result openAIWSClientReadResult) (coderws.MessageType, []byte, error) {
		if result.err == nil {
			r.requestNextRead()
		}
		return result.messageType, result.payload, result.err
	}

	for {
		select {
		case result := <-r.resultCh:
			return consumeResult(result)
		case <-r.done:
			select {
			case result := <-r.resultCh:
				return consumeResult(result)
			default:
				return 0, nil, errOpenAIWSConnClosed
			}
		case <-timeoutStart:
			startTimeout()
		case <-idleCh:
			// Run on the waiting goroutine so a new turn never races replay compression.
			idleCh = nil
			if controlCtx.Err() == nil && (timeoutActive == nil || timeoutActive()) {
				onIdle()
				onIdle = nil
			}
		case <-timeoutCh:
			return closeAndJoin(timeoutStatus, timeoutReason, context.DeadlineExceeded)
		case <-controlCtx.Done():
			return closeForControlCancel()
		}
	}
}

// ReadOpenAIWSClientMessage keeps one reader alive while control events send
// their close frame, then closes the transport and joins that reader.
func ReadOpenAIWSClientMessage(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
) (coderws.MessageType, []byte, error) {
	return readOpenAIWSClientMessageWithTimeoutStart(
		controlCtx,
		conn,
		timeout,
		timeoutStatus,
		timeoutReason,
		nil,
		nil,
	)
}

// readOpenAIWSClientMessageWithTimeoutStart supports readers whose timeout
// starts after a state transition, such as a completed passthrough turn. When
// timeoutActive is nil, a positive timeout starts immediately.
func readOpenAIWSClientMessageWithTimeoutStart(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
	timeoutStart <-chan struct{},
	timeoutActive func() bool,
) (coderws.MessageType, []byte, error) {
	if conn == nil {
		return 0, nil, errors.New("openai websocket client connection is nil")
	}
	if controlCtx == nil {
		controlCtx = context.Background()
	}

	readDone := make(chan openAIWSClientReadResult, 1)
	go func() {
		messageType, payload, err := conn.Read(context.Background())
		readDone <- openAIWSClientReadResult{messageType: messageType, payload: payload, err: err}
	}()

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	startTimeout := func() {
		if timeout <= 0 || (timeoutActive != nil && !timeoutActive()) {
			return
		}
		if timer == nil {
			timer = time.NewTimer(timeout)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
		}
		timeoutCh = timer.C
	}
	if timeoutActive == nil || timeoutActive() {
		startTimeout()
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	closeAndJoin := func(status coderws.StatusCode, reason string, cause error) (coderws.MessageType, []byte, error) {
		_ = conn.Close(status, reason)
		_ = conn.CloseNow()
		<-readDone
		return 0, nil, NewOpenAIWSClientCloseError(status, reason, cause)
	}

	for {
		select {
		case result := <-readDone:
			return result.messageType, result.payload, result.err
		case <-timeoutStart:
			startTimeout()
		case <-timeoutCh:
			return closeAndJoin(timeoutStatus, timeoutReason, context.DeadlineExceeded)
		case <-controlCtx.Done():
			cause := context.Cause(controlCtx)
			if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
				return closeAndJoin(
					coderws.StatusTryAgainLater,
					"websocket ingress capacity lease lost; please reconnect",
					cause,
				)
			}
			return closeAndJoin(coderws.StatusGoingAway, "websocket request canceled", cause)
		}
	}
}
