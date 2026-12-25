package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
)

const (
	minRetryDelay = 10 * time.Second
	maxRetryDelay = 5 * time.Minute
	// A Matrix session that lasted this long starts over with the shortest delay.
	stableAfter = 10 * time.Minute
)

// service answers HTTP requests for the whole life of the process, including
// while the Matrix client is starting or waiting to try again. Exiting instead
// would have the container restarted within seconds and use up the
// homeserver's login limit.
type service struct {
	mu      sync.RWMutex
	reason  string // why there is no app; empty while starting
	app     *App
	handler http.Handler

	lock *os.File // data directory lock, held until the process ends
}

func (s *service) set(app *App, handler http.Handler, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.app, s.handler, s.reason = app, handler, reason
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	app, handler, reason := s.app, s.handler, s.reason
	s.mu.RUnlock()
	switch {
	case r.URL.Path == "/livez":
		_, _ = w.Write([]byte("ok"))
	case r.URL.Path == "/healthz" && app != nil && app.ready.Load():
		_, _ = w.Write([]byte("ok"))
	case r.URL.Path == "/healthz" && reason != "":
		http.Error(w, "not ready: "+reason, http.StatusServiceUnavailable)
	case r.URL.Path == "/healthz":
		http.Error(w, "starting", http.StatusServiceUnavailable)
	case handler != nil:
		handler.ServeHTTP(w, r)
	default:
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Matrix MCP is not ready, see /healthz", http.StatusServiceUnavailable)
	}
}

// run keeps a Matrix client running until ctx ends, waiting longer after each failure.
// It starts once no other instance uses the data directory.
func (s *service) run(ctx context.Context, cfg Config, log zerolog.Logger) {
	if !s.waitForLock(ctx, cfg.DataDir, log) {
		return
	}
	for failures := 0; ctx.Err() == nil; {
		started := time.Now()
		err := s.runOnce(ctx, cfg, log)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= stableAfter {
			failures = 0
		}
		delay := retryDelay(failures, err)
		failures++
		s.set(nil, nil, failureReason(err))
		log.Error().Err(err).Stringer("retry_in", delay).Msg("Matrix client is not running")
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

// runOnce starts the Matrix client and returns when it can't continue.
func (s *service) runOnce(ctx context.Context, cfg Config, log zerolog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	app, err := NewApp(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer app.Close()
	handler, err := newHandler(ctx, app)
	if err != nil {
		return err
	}
	s.set(app, handler, "")
	defer s.set(nil, nil, "")
	return app.Run(ctx)
}

func newHandler(ctx context.Context, app *App) (http.Handler, error) {
	mux := http.NewServeMux()
	server := newMCPServer(app)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	var oauth *OAuth
	if app.cfg.PublicURL != "" {
		var err error
		if oauth, err = NewOAuth(ctx, app.db, app.cfg.PublicURL, app.cli.UserID.String(), app.verifyLogin); err != nil {
			return nil, fmt.Errorf("set up OAuth: %w", err)
		}
		oauth.Register(mux)
		app.log.Info().Str("issuer", app.cfg.PublicURL).Msg("OAuth enabled for custom connectors")
	}
	app.uploads.Register(mux)
	mux.Handle("/mcp", requireAuth(app.cfg.BearerToken, oauth, mcpHandler))
	return mux, nil
}

// retryDelay doubles with every failure in a row and honors the homeserver's retry_after_ms.
func retryDelay(failures int, err error) time.Duration {
	delay := maxRetryDelay
	// More attempts with rejected credentials only use up the login limit.
	if failures < 5 && !errors.Is(err, mautrix.MForbidden) {
		delay = min(minRetryDelay<<failures, maxRetryDelay)
	}
	var respErr mautrix.RespError
	if errors.As(err, &respErr) {
		if ms, ok := respErr.ExtraData["retry_after_ms"].(float64); ok {
			delay = max(delay, min(time.Duration(ms)*time.Millisecond, time.Hour))
		}
	}
	return delay
}

// failureReason describes err for /healthz, which is public. The log has the full error.
func failureReason(err error) string {
	var httpErr mautrix.HTTPError
	switch {
	case errors.Is(err, mautrix.MLimitExceeded):
		return "the homeserver is rate limiting requests"
	case errors.Is(err, mautrix.MForbidden):
		return "the homeserver refused the login or another request (M_FORBIDDEN)"
	case errors.Is(err, mautrix.MUnknownToken):
		return "the homeserver rejected the Matrix session"
	case errors.As(err, &httpErr) && httpErr.Response != nil:
		return fmt.Sprintf("the homeserver returned HTTP %d", httpErr.Response.StatusCode)
	case errors.As(err, &httpErr):
		return "the homeserver is unreachable"
	default:
		return "startup failed, see the server log"
	}
}
