package mcpserver

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

type contextKey int

const agentContextKey contextKey = iota

// rateLimitPerMinute caps tool traffic per agent token.
const rateLimitPerMinute = 60

// Server is a standalone MCP endpoint backed by a picoclaw workspace. It
// shares files with the gateway but never joins its process.
type Server struct {
	workspace string
	cfg       Config
	mcp       *mcp.Server

	rlMu    sync.Mutex
	rl      map[string]*rateWindow
	auditMu sync.Mutex

	cfgMu    sync.RWMutex
	cfgMtime time.Time
}

type rateWindow struct {
	start time.Time
	count int
}

// New builds a server for the given workspace and config.
func New(workspace string, cfg Config) *Server {
	s := &Server{workspace: workspace, cfg: cfg, rl: map[string]*rateWindow{}}
	if st, err := os.Stat(ConfigPath(workspace)); err == nil {
		s.cfgMtime = st.ModTime()
	}
	s.mcp = mcp.NewServer(&mcp.Implementation{
		Name:    "picoclaw-memory",
		Version: config.Version,
	}, nil)
	s.registerTools()
	return s
}

// currentConfig returns the config, reloading it when the file changed so
// that revocation and scope edits take effect without a restart.
func (s *Server) currentConfig() Config {
	s.cfgMu.RLock()
	unchanged := true
	if st, err := os.Stat(ConfigPath(s.workspace)); err == nil {
		unchanged = !st.ModTime().After(s.cfgMtime)
	}
	cfg := s.cfg
	s.cfgMu.RUnlock()
	if unchanged {
		return cfg
	}
	st, err := os.Stat(ConfigPath(s.workspace))
	if err != nil {
		return cfg
	}
	loaded, err := LoadConfig(s.workspace)
	if err != nil {
		log.Printf("mcp: reload config failed (keeping previous): %v", err)
		return cfg
	}
	s.cfgMu.Lock()
	s.cfg = loaded
	s.cfgMtime = st.ModTime()
	s.cfgMu.Unlock()
	return loaded
}

// allowRate reports whether the agent may make another request this minute.
func (s *Server) allowRate(agent string) bool {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	w := s.rl[agent]
	if w == nil || now.Sub(w.start) >= time.Minute {
		s.rl[agent] = &rateWindow{start: now, count: 1}
		return true
	}
	if w.count >= rateLimitPerMinute {
		return false
	}
	w.count++
	return true
}

// audit appends one JSON line per authenticated request. The file lives next
// to the gateway logs and is owner-only.
func (s *Server) audit(agent, remote, method, path string, status, bytes int, dur time.Duration) {
	dir := filepath.Join(s.workspace, "logs")
	_ = os.MkdirAll(dir, 0o700)
	f, err := os.OpenFile(filepath.Join(dir, "mcp-audit.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("mcp: audit open: %v", err)
		return
	}
	defer func() { _ = f.Close() }()
	line, err := json.Marshal(map[string]any{
		"time":    time.Now().UTC().Format(time.RFC3339),
		"agent":   agent,
		"remote":  remote,
		"method":  method,
		"path":    path,
		"status":  status,
		"bytes":   bytes,
		"elapsed": dur.Milliseconds(),
	})
	if err != nil {
		return
	}
	s.auditMu.Lock()
	_, _ = f.Write(append(line, '\n'))
	s.auditMu.Unlock()
}

// statusRecorder captures the response code and body size for the audit log.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func agentFrom(ctx context.Context) (Agent, bool) {
	a, ok := ctx.Value(agentContextKey).(Agent)
	return a, ok
}

// Handler returns the HTTP handler: /mcp (authenticated) and /healthz.
func (s *Server) Handler() http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s.mcp
	}, &mcp.StreamableHTTPOptions{JSONResponse: true})

	mux := http.NewServeMux()
	mux.Handle("/mcp", s.authenticate(streamable))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.currentConfig()
		if len(cfg.Agents) == 0 {
			http.Error(w, "mcp: no agents configured in mcp/config.json", http.StatusServiceUnavailable)
			return
		}
		header := r.Header.Get("Authorization")
		token, hasScheme := strings.CutPrefix(header, "Bearer ")
		// Require the canonical "Bearer <token>" form: "Bearer<token>" or a
		// bare token must not authenticate.
		agent, ok := Agent{}, false
		if hasScheme {
			agent, ok = cfg.AgentByTokenConstantTime(strings.TrimSpace(token))
		}
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !s.allowRate(agent.Name) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		rec := &statusRecorder{ResponseWriter: w}
		start := time.Now()
		ctx := context.WithValue(r.Context(), agentContextKey, agent)
		next.ServeHTTP(rec, r.WithContext(ctx))
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		s.audit(agent.Name, r.RemoteAddr, r.Method, r.URL.Path, status, rec.bytes, time.Since(start))
	})
}

// Addr returns the listen address.
func (s *Server) Addr() string {
	return net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
}

// ListenAndServe runs until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{
		Addr:    s.Addr(),
		Handler: s.Handler(),
		// A slow or stalled client must not hold a connection forever.
		// No WriteTimeout: MCP tool calls may legitimately read large
		// transcripts and we let the handler's own context bound work.
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		return err
	}
}
