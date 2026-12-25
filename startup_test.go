package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"
)

const (
	testUser   = id.UserID("@bot:example.test")
	testDevice = id.DeviceID("PASSDEVICE")
)

// passwordHomeserver is a homeserver with one password account and one device.
type passwordHomeserver struct {
	*httptest.Server
	mu           sync.Mutex
	down         bool
	loginError   string // body of a 429 response
	token        string // the valid access token
	keys         *mautrix.DeviceKeys
	logins       int
	loginDevices []id.DeviceID
	uploaded     []string // Ed25519 key of every device key upload
	requests     int
	syncing      int // open long polls
}

func newPasswordHomeserver(t *testing.T) *passwordHomeserver {
	hs := &passwordHomeserver{}
	hs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hs.longPoll(r) {
			return
		}
		hs.mu.Lock()
		defer hs.mu.Unlock()
		hs.requests++
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, body string) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
		if hs.down {
			fail(http.StatusBadGateway, `bad gateway`)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/_matrix/client/v3")
		if path == "/login" {
			var req mautrix.ReqLogin
			_ = json.NewDecoder(r.Body).Decode(&req)
			hs.logins++
			hs.loginDevices = append(hs.loginDevices, req.DeviceID)
			if hs.loginError != "" {
				fail(http.StatusTooManyRequests, hs.loginError)
				return
			}
			hs.token = "session-" + strings.Repeat("x", hs.logins)
			_ = json.NewEncoder(w).Encode(mautrix.RespLogin{UserID: testUser, DeviceID: testDevice, AccessToken: hs.token})
			return
		}
		if hs.token == "" || r.Header.Get("Authorization") != "Bearer "+hs.token {
			fail(http.StatusUnauthorized, `{"errcode":"M_UNKNOWN_TOKEN"}`)
			return
		}
		switch path {
		case "/account/whoami":
			_ = json.NewEncoder(w).Encode(mautrix.RespWhoami{UserID: testUser, DeviceID: testDevice})
		case "/keys/query":
			resp := mautrix.RespQueryKeys{DeviceKeys: map[id.UserID]map[id.DeviceID]mautrix.DeviceKeys{testUser: {}}}
			if hs.keys != nil {
				resp.DeviceKeys[testUser][testDevice] = *hs.keys
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/keys/upload":
			var upload mautrix.ReqUploadKeys
			_ = json.NewDecoder(r.Body).Decode(&upload)
			if upload.DeviceKeys != nil {
				hs.keys = upload.DeviceKeys
				hs.uploaded = append(hs.uploaded, upload.DeviceKeys.Keys.GetEd25519(testDevice).String())
			}
			_, _ = io.WriteString(w, `{"one_time_key_counts":{"signed_curve25519":50}}`)
		case "/sync":
			_, _ = io.WriteString(w, `{"next_batch":"s1"}`)
		case "/joined_rooms":
			_, _ = io.WriteString(w, `{"joined_rooms":[]}`)
		case "/user/" + testUser.String() + "/filter":
			_, _ = io.WriteString(w, `{"filter_id":"1"}`)
		default:
			t.Errorf("unexpected Matrix request %s %s", r.Method, r.URL.Path)
			fail(http.StatusNotFound, `{}`)
		}
	}))
	t.Cleanup(hs.Close)
	return hs
}

// longPoll holds a repeated sync request open until the client goes away.
func (hs *passwordHomeserver) longPoll(r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/sync") || r.URL.Query().Get("timeout") == "0" {
		return false
	}
	hs.change(func() { hs.syncing++ })
	<-r.Context().Done()
	hs.change(func() { hs.syncing-- })
	return true
}

// change edits the homeserver's state between requests.
func (hs *passwordHomeserver) change(f func()) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	f()
}

func (hs *passwordHomeserver) config(t *testing.T) Config {
	return Config{Homeserver: hs.URL, UserID: testUser.String(), Password: "test-password", PickleKey: "test-pickle",
		BearerToken: strings.Repeat("s", 32), DataDir: t.TempDir()}
}

func startAndClose(t *testing.T, cfg Config) {
	t.Helper()
	app, err := NewApp(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	app.Close()
}

func TestPasswordSessionIsReused(t *testing.T) {
	hs := newPasswordHomeserver(t)
	cfg := hs.config(t)
	startAndClose(t, cfg)
	startAndClose(t, cfg)
	if hs.logins != 1 {
		t.Fatalf("expected the second start to reuse the session, got %d logins", hs.logins)
	}

	// An unreachable homeserver must not cost a login or the saved session.
	hs.change(func() { hs.down = true })
	if app, err := NewApp(t.Context(), cfg, zerolog.Nop()); err == nil {
		app.Close()
		t.Fatal("started without a homeserver")
	}
	hs.change(func() { hs.down = false })
	startAndClose(t, cfg)
	if hs.logins != 1 {
		t.Fatalf("expected the session to survive an outage, got %d logins", hs.logins)
	}

	// A rejected session is replaced by one login for the same device.
	hs.change(func() { hs.token = "" })
	startAndClose(t, cfg)
	startAndClose(t, cfg)
	if hs.logins != 2 || hs.loginDevices[1] != testDevice {
		t.Fatalf("expected one more login for the same device, got %d logins for %v", hs.logins, hs.loginDevices)
	}
}

func TestSavedSessionIsEncrypted(t *testing.T) {
	ctx, s := t.Context(), testStore(t)
	want := savedSession{testUser, testDevice, "secret-token"}
	if err := s.SaveSession(ctx, "pickle", want); err != nil {
		t.Fatal(err)
	}
	if raw, _ := s.GetKV(ctx, sessionKey); raw == "" || strings.Contains(raw, "secret-token") {
		t.Errorf("session stored in the clear: %q", raw)
	}
	if got, err := s.LoadSession(ctx, "pickle"); err != nil || got == nil || *got != want {
		t.Errorf("load session: %v, %v", got, err)
	}
	if got, err := s.LoadSession(ctx, "other pickle"); err != nil || got != nil {
		t.Errorf("session opened with a different PICKLE_KEY: %v, %v", got, err)
	}
}

func TestLostDeviceKeysArePublishedAgain(t *testing.T) {
	hs := newPasswordHomeserver(t)
	cfg := hs.config(t)
	app, err := NewApp(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if err = app.store.SetKV(t.Context(), "verified_device", testDevice.String()); err != nil {
		t.Fatal(err)
	}
	if err = app.cli.Store.SaveNextBatch(t.Context(), testUser, "sync-token"); err != nil {
		t.Fatal(err)
	}
	app.Close()

	// The homeserver removed the device, which ends its session and drops its keys.
	hs.change(func() { hs.token, hs.keys = "", nil })
	app, err = NewApp(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if len(hs.uploaded) != 2 || hs.uploaded[0] != hs.uploaded[1] {
		t.Errorf("expected the same device keys to be uploaded twice, got %v", hs.uploaded)
	}
	if v, _ := app.store.GetKV(t.Context(), "verified_device"); v != "" {
		t.Error("device still counts as verified after losing its cross-signature")
	}
	if next, err := app.cli.Store.LoadNextBatch(t.Context(), testUser); err != nil || next != "sync-token" {
		t.Errorf("sync position not kept: %q, %v", next, err)
	}
}

func TestInterruptedKeyUploadIsAccepted(t *testing.T) {
	hs := newPasswordHomeserver(t)
	cfg := hs.config(t)
	app, err := NewApp(t.Context(), cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.db.Exec(t.Context(), `UPDATE crypto_account SET shared = false`); err != nil {
		t.Fatal(err)
	}
	app.Close()
	startAndClose(t, cfg)

	// Someone else's keys under this device ID are still an error.
	hs.change(func() { hs.keys.Keys[id.NewDeviceKeyID(id.KeyAlgorithmEd25519, testDevice)] = "other" })
	if app, err := NewApp(t.Context(), cfg, zerolog.Nop()); err == nil {
		app.Close()
		t.Fatal("accepted a different identity key")
	}
}

func TestServiceReportsWhyItIsNotReady(t *testing.T) {
	hs := newPasswordHomeserver(t)
	hs.loginError = `{"errcode":"M_LIMIT_EXCEEDED","error":"Too many login attempts","retry_after_ms":60000}`
	svc := &service{}
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.String()
	}
	if code, body := get("/healthz"); code != 503 || !strings.Contains(body, "starting") {
		t.Errorf("before the first attempt: %d %q", code, body)
	}
	done := make(chan struct{})
	cfg := hs.config(t)
	go func() {
		defer close(done)
		svc.run(t.Context(), cfg, zerolog.Nop())
	}()
	t.Cleanup(func() { <-done; svc.unlock() })
	var code int
	var body string
	for range 200 {
		if code, body = get("/healthz"); strings.Contains(body, "rate limiting") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code != 503 || !strings.Contains(body, "rate limiting") {
		t.Errorf("after a rate-limited login: %d %q", code, body)
	}
	if code, _ := get("/livez"); code != 200 {
		t.Errorf("a waiting process should count as alive, got %d", code)
	}
	if code, _ := get("/mcp"); code != 503 {
		t.Errorf("MCP requests should be refused while not ready, got %d", code)
	}
	time.Sleep(50 * time.Millisecond)
	hs.change(func() {
		if hs.logins != 1 {
			t.Errorf("expected one login attempt before the retry delay, got %d", hs.logins)
		}
	})
}

func TestRetryDelayAndReason(t *testing.T) {
	hs := newPasswordHomeserver(t)
	cfg := hs.config(t)
	startError := func() error {
		app, err := NewApp(t.Context(), cfg, zerolog.Nop())
		if err == nil {
			app.Close()
			t.Fatal("expected startup to fail")
		}
		return err
	}
	hs.loginError = `{"errcode":"M_LIMIT_EXCEEDED","retry_after_ms":90000}`
	if d := retryDelay(0, startError()); d != 90*time.Second {
		t.Errorf("retry_after_ms not honored: %s", d)
	}
	hs.loginError = `{"errcode":"M_FORBIDDEN","error":"wrong password for secret-name"}`
	err := startError()
	if d := retryDelay(0, err); d != maxRetryDelay {
		t.Errorf("rejected credentials retried after %s", d)
	}
	if reason := failureReason(err); !strings.Contains(reason, "M_FORBIDDEN") || strings.Contains(reason, "secret-name") {
		t.Errorf("reason for rejected credentials: %q", reason)
	}
	hs.change(func() { hs.down = true })
	if reason := failureReason(startError()); !strings.Contains(reason, "HTTP 502") {
		t.Errorf("reason for a gateway error: %q", reason)
	}
	hs.Server.Close()
	err = startError()
	if reason := failureReason(err); !strings.Contains(reason, "unreachable") {
		t.Errorf("reason for a connection error: %q", reason)
	}
	for failures, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, maxRetryDelay, maxRetryDelay} {
		if d := retryDelay(failures, err); d != want {
			t.Errorf("delay after %d failures is %s, want %s", failures, d, want)
		}
	}
	if reason := failureReason(errors.New("open " + filepath.Join("secret", "path"))); strings.Contains(reason, "secret") {
		t.Errorf("reason exposes internal details: %q", reason)
	}
}

func TestRunStopsWhenSessionIsRejected(t *testing.T) {
	hs := newPasswordHomeserver(t)
	app, err := NewApp(t.Context(), hs.config(t), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	hs.change(func() { hs.token = "" })
	if err := app.Run(t.Context()); !errors.Is(err, mautrix.MUnknownToken) {
		t.Fatalf("expected the rejected session to end the sync loop, got %v", err)
	}
}
