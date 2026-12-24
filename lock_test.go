package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain runs the real server when a test starts this binary as a child process.
func TestMain(m *testing.M) {
	if os.Getenv("MATRIX_MCP_TEST_SERVER") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestLockDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	first, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockDataDir(dir); !errors.Is(err, errLocked) {
		if err == nil {
			_ = second.Close()
		}
		t.Fatalf("expected the second lock to fail, got %v", err)
	}
	_ = first.Close()
	again, err := lockDataDir(dir)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	_ = again.Close()

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := lockDataDir(file); err == nil || errors.Is(err, errLocked) {
		t.Errorf("an unusable directory should not look like a held lock: %v", err)
	}
}

// serverProcess is the server running as a separate process.
type serverProcess struct {
	*exec.Cmd
	url  string
	log  string
	done chan error
}

func startServerProcess(t *testing.T, cfg Config) *serverProcess {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	out, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p := &serverProcess{Cmd: exec.Command(os.Args[0]), url: "http://" + addr, log: out.Name(), done: make(chan error, 1)}
	p.Env = append(os.Environ(), "MATRIX_MCP_TEST_SERVER=1", "LISTEN_ADDR="+addr, "DATA_DIR="+cfg.DataDir,
		"MATRIX_HOMESERVER="+cfg.Homeserver, "MATRIX_USER_ID="+cfg.UserID, "MATRIX_PASSWORD="+cfg.Password,
		"PICKLE_KEY="+cfg.PickleKey, "MCP_BEARER_TOKEN="+cfg.BearerToken)
	p.Stdout, p.Stderr = out, out
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.Wait() }()
	t.Cleanup(func() {
		_ = p.Process.Kill()
		if t.Failed() {
			b, _ := os.ReadFile(p.log)
			t.Logf("server %s:\n%s", addr, b)
		}
	})
	return p
}

func (p *serverProcess) get(path string) (int, string) {
	resp, err := http.Get(p.url + path)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// waitFor polls path until it returns code and a body containing text.
func (p *serverProcess) waitFor(t *testing.T, path string, code int, text string) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		gotCode, body := p.get(path)
		if gotCode == code && strings.Contains(body, text) {
			return
		}
		last = fmt.Sprintf("%d %s", gotCode, body)
	}
	t.Fatalf("%s never returned %d %q, last: %s", path, code, text, last)
}

// end stops the process and returns its error once it is gone.
func (p *serverProcess) end(t *testing.T, sig os.Signal) error {
	t.Helper()
	if err := p.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-p.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("still running 5 seconds after %s", sig)
		return nil
	}
}

func TestSecondProcessWaitsForDataDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs SIGTERM")
	}
	hs := newPasswordHomeserver(t)
	cfg := hs.config(t)
	requests := func() (n int) {
		hs.change(func() { n = hs.requests })
		return n
	}
	// startWaiting starts a process while another one holds the lock.
	startWaiting := func() *serverProcess {
		t.Helper()
		before := requests()
		p := startServerProcess(t, cfg)
		p.waitFor(t, "/healthz", 503, "waiting for another instance")
		if code, body := p.get("/livez"); code != 200 {
			t.Fatalf("a waiting instance must pass the restart check, got %d %s", code, body)
		}
		if code, _ := p.get("/mcp"); code != 503 {
			t.Errorf("a waiting instance answered an MCP request with %d", code)
		}
		time.Sleep(3 * lockPollInterval)
		if n := requests() - before; n != 0 {
			t.Errorf("%d homeserver requests while waiting", n)
		}
		return p
	}

	first := startServerProcess(t, cfg)
	first.waitFor(t, "/healthz", 200, "ok")
	for sync := false; !sync; time.Sleep(10 * time.Millisecond) {
		hs.change(func() { sync = hs.syncing > 0 })
	}

	second := startWaiting()
	if err := first.end(t, syscall.SIGTERM); err != nil {
		t.Errorf("SIGTERM should end the server cleanly, got %v", err)
	}
	second.waitFor(t, "/healthz", 200, "ok")

	third := startWaiting()
	if err := second.end(t, syscall.SIGKILL); err == nil {
		t.Error("expected a killed process to report an error")
	}
	third.waitFor(t, "/healthz", 200, "ok")

	// A waiting instance can be stopped too, and leaves the running one alone.
	fourth := startWaiting()
	if err := fourth.end(t, syscall.SIGTERM); err != nil {
		t.Errorf("SIGTERM while waiting: %v", err)
	}
	if code, body := third.get("/healthz"); code != 200 {
		t.Errorf("running instance after the waiting one stopped: %d %s", code, body)
	}
	if err := third.end(t, syscall.SIGTERM); err != nil {
		t.Errorf("last instance: %v", err)
	}
	hs.change(func() {
		if hs.logins != 1 || len(hs.uploaded) != 1 {
			t.Errorf("expected one login and one device key upload in total, got %d and %d", hs.logins, len(hs.uploaded))
		}
	})
}
