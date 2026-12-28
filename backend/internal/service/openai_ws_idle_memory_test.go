package service

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Do not let the test upstream retain copies of every request.
type memoryProbeUpstream struct{ *openAIWSCaptureConn }

func (*memoryProbeUpstream) WriteJSON(context.Context, any) error { return nil }

// Run with -bench BenchmarkWSIdleLargeRequests -benchtime=1x -benchmem.
// Ramp up sequentially so the idle sample measures 40 live sessions without
// mixing in simultaneous parsing or real upstream traffic.
func BenchmarkWSIdleLargeRequests(b *testing.B) {
	const sessions = 40
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	ws := &cfg.Gateway.OpenAIWS
	ws.Enabled, ws.APIKeyEnabled, ws.ResponsesWebsocketsV2 = true, true, true
	ws.MaxConnsPerAccount, ws.MaxIdlePerAccount, ws.QueueLimitPerConn = 1, 1, 8
	ws.DialTimeoutSeconds, ws.ReadTimeoutSeconds, ws.WriteTimeoutSeconds = 10, 10, 10
	ws.IngressInterTurnIdleTimeoutSeconds = 300
	// Mix unique ASCII and repeated text in each block. This is synthetic,
	// not a prediction of the compression ratio of production requests.
	rng := rand.New(rand.NewPCG(17, 29))
	content := make([]byte, 11<<19)
	for i := range content {
		content[i] = 'x'
		if i%256 < 96 {
			content[i] = 'a' + byte(rng.Uint32()%26)
		}
	}
	payload := append([]byte(`{"type":"response.create","model":"gpt-5.1","store":false,"input":[{"role":"user","content":"`), content...)
	payload = append(payload, []byte(`"}]}`)...)
	heap := func() uint64 { runtime.GC(); var m runtime.MemStats; runtime.ReadMemStats(&m); return m.HeapAlloc }
	for b.Loop() {
		func() {
			base := heap()
			var peak uint64
			done := make(chan error, sessions)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				conn.SetReadLimit(8 << 20)
				_, body, err := conn.Read(r.Context())
				if err != nil {
					done <- err
					return
				}
				upstream := &memoryProbeUpstream{&openAIWSCaptureConn{events: [][]byte{[]byte(`{"type":"response.completed","response":{"id":"resp_test","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)}}}
				pool := newOpenAIWSConnPool(cfg)
				defer pool.Close()
				pool.setClientDialerForTest(&openAIWSSingleConnDialer{conn: upstream})
				svc := &OpenAIGatewayService{cfg: cfg, cache: &stubGatewayCache{}, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
				account := &Account{ID: 114, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "sk-test"}, Extra: map[string]any{"responses_websockets_v2_enabled": true}}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r
				done <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "sk-test", body, nil)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			clients := make([]*coderws.Conn, 0, sessions)
			defer func() {
				for _, client := range clients {
					if client != nil {
						_ = client.CloseNow()
					}
				}
			}()
			for range sessions {
				client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
				require.NoError(b, err)
				clients = append(clients, client)
				require.NoError(b, client.Write(ctx, coderws.MessageText, payload))
				_, _, err = client.Read(ctx)
				require.NoError(b, err)
				var stats runtime.MemStats
				runtime.ReadMemStats(&stats)
				if stats.HeapAlloc > peak {
					peak = stats.HeapAlloc
				}
			}
			require.Empty(b, done)
			// Let the last relay finish its post-response bookkeeping.
			time.Sleep(wsIdleCompressionDelay + 500*time.Millisecond)
			idle := heap()
			if path := os.Getenv("SUB2API_WS_BENCH_HEAP"); path != "" {
				file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				require.NoError(b, err)
				require.NoError(b, pprof.WriteHeapProfile(file))
				require.NoError(b, file.Close())
			}
			for i, client := range clients {
				require.NoError(b, client.CloseNow())
				clients[i] = nil
			}
			for range clients {
				select {
				case <-done:
				case <-ctx.Done():
					b.Fatal(ctx.Err())
				}
			}
			server.Close()
			b.Logf("heap MiB: baseline %.1f max sampled after response %.1f idle %.1f closed %.1f", float64(base)/(1<<20), float64(peak)/(1<<20), float64(idle)/(1<<20), float64(heap())/(1<<20))
		}()
	}
}
