package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestReadOpenAIWSClientMessage_ControlCloseFrames(t *testing.T) {
	tests := []struct {
		name          string
		timeout       time.Duration
		timeoutStatus coderws.StatusCode
		timeoutReason string
		cancelCause   error
		wantStatus    coderws.StatusCode
		wantReason    string
	}{
		{
			name:          "inter-turn idle sends normal close",
			timeout:       25 * time.Millisecond,
			timeoutStatus: coderws.StatusNormalClosure,
			timeoutReason: "websocket idle timeout",
			wantStatus:    coderws.StatusNormalClosure,
			wantReason:    "websocket idle timeout",
		},
		{
			name:          "first message timeout sends policy close",
			timeout:       25 * time.Millisecond,
			timeoutStatus: coderws.StatusPolicyViolation,
			timeoutReason: "missing first response.create message",
			wantStatus:    coderws.StatusPolicyViolation,
			wantReason:    "missing first response.create message",
		},
		{
			name:        "lease loss sends retry close",
			cancelCause: ErrOpenAIWSIngressLeaseLost,
			wantStatus:  coderws.StatusTryAgainLater,
			wantReason:  "websocket ingress capacity lease lost; please reconnect",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controlCtx, cancelControl := context.WithCancelCause(context.Background())
			defer cancelControl(context.Canceled)
			serverResult := make(chan error, 1)
			readStarted := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					serverResult <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				close(readStarted)
				_, _, err = ReadOpenAIWSClientMessage(
					controlCtx,
					conn,
					tt.timeout,
					tt.timeoutStatus,
					tt.timeoutReason,
				)
				serverResult <- err
			}))
			defer server.Close()

			dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			cancelDial()
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()
			<-readStarted
			if tt.cancelCause != nil {
				cancelControl(tt.cancelCause)
			}

			readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
			_, _, err = clientConn.Read(readCtx)
			cancelRead()
			var clientClose coderws.CloseError
			require.ErrorAs(t, err, &clientClose)
			require.Equal(t, tt.wantStatus, clientClose.Code)
			require.Equal(t, tt.wantReason, clientClose.Reason)

			select {
			case serverErr := <-serverResult:
				var closeErr *OpenAIWSClientCloseError
				require.ErrorAs(t, serverErr, &closeErr)
				require.Equal(t, tt.wantStatus, closeErr.StatusCode())
				require.Equal(t, tt.wantReason, closeErr.Reason())
			case <-time.After(time.Second):
				t.Fatal("server read goroutine did not exit after close handshake")
			}
		})
	}
}

func TestReadOpenAIWSClientMessage_ParentCancellationStillJoinsRead(t *testing.T) {
	controlCtx, cancelControl := context.WithCancelCause(context.Background())
	serverResult := make(chan error, 1)
	readStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverResult <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		close(readStarted)
		_, _, err = ReadOpenAIWSClientMessage(controlCtx, conn, 0, 0, "")
		serverResult <- err
	}))
	defer server.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()
	<-readStarted
	cancelControl(errors.New("server shutting down"))
	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Second)
	_, _, err = clientConn.Read(readCtx)
	cancelRead()
	var clientClose coderws.CloseError
	require.ErrorAs(t, err, &clientClose)
	require.Equal(t, coderws.StatusGoingAway, clientClose.Code)
	require.Equal(t, "websocket request canceled", clientClose.Reason)

	select {
	case <-serverResult:
	case <-time.After(time.Second):
		t.Fatal("server read goroutine leaked after parent cancellation")
	}
}

func TestOpenAIWSClientReader_RespondsToPingDuringInFlightTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ready := make(chan struct{})
	allowTurn2Read := make(chan struct{})
	turn2Received := make(chan string, 1)
	serverDone := make(chan error, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			serverDone <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		reader1 := getOrStartOpenAIWSClientReader(ginCtx, conn)
		reader2 := getOrStartOpenAIWSClientReader(ginCtx, conn)
		if reader1 != reader2 {
			serverDone <- errors.New("expected reader reuse across attempts on same gin.Context")
			return
		}
		close(ready)

		// Simulate a long in-flight Turn 1 where the handler has not yet called ReadMessage.
		<-allowTurn2Read
		msgType, payload, err := reader1.ReadMessage(
			r.Context(),
			time.Second,
			coderws.StatusNormalClosure,
			"websocket idle timeout",
			nil,
			nil,
		)
		if err != nil {
			serverDone <- err
			return
		}
		if msgType != coderws.MessageText {
			serverDone <- errors.New("unexpected message type")
			return
		}
		turn2Received <- string(payload)

		// Now Turn 2 is in flight; reader must still answer pings until client closes.
		_, _, err = reader1.ReadMessage(
			r.Context(),
			time.Second,
			coderws.StatusNormalClosure,
			"websocket idle timeout",
			nil,
			nil,
		)
		serverDone <- err
	}))
	defer server.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()
	// coder/websocket clients must also keep a reader active to receive Pong frames.
	_ = clientConn.CloseRead(context.Background())

	<-ready

	// Client pings twice while Turn 1 is still in flight (server has not called ReadMessage).
	for i := 0; i < 2; i++ {
		pingCtx, cancelPing := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err = clientConn.Ping(pingCtx)
		cancelPing()
		require.NoError(t, err, "client ping %d must receive pong while turn 1 is in flight", i+1)
	}

	// Send Turn 2 payload and let server consume it.
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","turn":2}`)))
	cancelWrite()
	close(allowTurn2Read)

	select {
	case got := <-turn2Received:
		require.Equal(t, `{"type":"response.create","turn":2}`, got)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for turn 2 message")
	}

	// Ping again while Turn 2 is in flight.
	pingCtx, cancelPing := context.WithTimeout(context.Background(), 300*time.Millisecond)
	err = clientConn.Ping(pingCtx)
	cancelPing()
	require.NoError(t, err, "client ping must receive pong while turn 2 is in flight")

	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
	select {
	case err := <-serverDone:
		require.Error(t, err)
	case <-time.After(time.Second):
		t.Fatal("server did not exit after client close")
	}
}

func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_AnswersClientPingDuringSlowUpstreamTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	// Upstream emits response.created immediately, then stays silent for 350ms
	// (simulating long reasoning/prefill) before emitting response.completed.
	upstreamConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"resp_slow_ping_1","model":"gpt-5.5"}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_slow_ping_1","model":"gpt-5.5","usage":{"input_tokens":10,"output_tokens":5}}}`),
			[]byte(`{"type":"response.created","response":{"id":"resp_slow_ping_2","model":"gpt-5.5"}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_slow_ping_2","model":"gpt-5.5","usage":{"input_tokens":12,"output_tokens":6}}}`),
		},
		readDelays: []time.Duration{
			0,
			350 * time.Millisecond,
			0,
			350 * time.Millisecond,
		},
	}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSSingleConnDialer{conn: upstreamConn})
	defer pool.Close()

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &httpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &Account{
		ID:          9199,
		Name:        "openai-ingress-slow-ping",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	serverErrCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req

		msgType, firstMessage, readErr := ReadOpenAIWSClientMessage(
			r.Context(),
			conn,
			3*time.Second,
			coderws.StatusPolicyViolation,
			"missing first response.create message",
		)
		if readErr != nil || (msgType != coderws.MessageText && msgType != coderws.MessageBinary) {
			serverErrCh <- readErr
			return
		}
		serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	// Run 2 turns, pinging during the 350ms upstream silence on each turn.
	for turn := 1; turn <= 2; turn++ {
		writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
		require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.5","stream":true}`)))
		cancelWrite()

		readCreatedCtx, cancelCreated := context.WithTimeout(context.Background(), 3*time.Second)
		_, createdMsg, err := clientConn.Read(readCreatedCtx)
		cancelCreated()
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(createdMsg, "type").String())

		// Client reads concurrently (just like real WS clients) while pinging with a
		// timeout shorter than the 350ms upstream delay. Without a persistent server
		// read pump, this Ping times out waiting for Pong.
		completedCh := make(chan error, 1)
		go func() {
			readDoneCtx, cancelDone := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancelDone()
			_, doneMsg, rerr := clientConn.Read(readDoneCtx)
			if rerr != nil {
				completedCh <- rerr
				return
			}
			if got := gjson.GetBytes(doneMsg, "type").String(); got != "response.completed" {
				completedCh <- errors.New("unexpected event: " + got)
				return
			}
			completedCh <- nil
		}()

		pingCtx, cancelPing := context.WithTimeout(context.Background(), 150*time.Millisecond)
		pingErr := clientConn.Ping(pingCtx)
		cancelPing()
		require.NoError(t, pingErr, "turn %d: ping must receive pong during silent upstream wait", turn)

		require.NoError(t, <-completedCh)
	}

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-serverErrCh:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not exit after client close")
	}
}
