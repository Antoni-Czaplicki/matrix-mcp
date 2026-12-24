package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
)

func put(t *testing.T, h http.Handler, path string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPut, path, body))
	return w
}

func uploadHandler(u *uploads) http.Handler {
	mux := http.NewServeMux()
	u.Register(mux)
	return mux
}

// A file goes from the upload link to a room, also to a second one, and arrives
// intact in encrypted rooms.
func TestUploadAndSendFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	jpeg := append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte("picture"), 100)...)
	var media []byte
	var sent event.MessageEventContent
	homeserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/upload"):
			media = body
			writeJSON(w, http.StatusOK, map[string]string{"content_uri": "mxc://example.test/file"})
		case strings.Contains(r.URL.Path, "/send/m.room.message/"):
			sent = event.MessageEventContent{}
			_ = json.Unmarshal(body, &sent)
			writeJSON(w, http.StatusOK, map[string]string{"event_id": "$sent"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(homeserver.Close)
	cli, err := mautrix.NewClient(homeserver.URL, "@me:example.test", "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	app := enabledToolsTestApp(t, Config{PublicURL: "https://mcp.example.test"})
	app.cli = cli
	app.rooms.rooms[allowedRoom] = &RoomInfo{ID: allowedRoom, Name: "Plain chat", joined: true}
	app.rooms.rooms["!secret:example.test"] = &RoomInfo{ID: "!secret:example.test", Name: "Secret chat", joined: true, Encrypted: true}
	_, call := connectTestTools(ctx, t, app)

	var link struct {
		UploadID  string `json:"upload_id"`
		UploadURL string `json:"upload_url"`
		Command   string `json:"command"`
	}
	if err := json.Unmarshal([]byte(call("create_upload", map[string]any{}, false)), &link); err != nil {
		t.Fatal(err)
	}
	if want := "https://mcp.example.test/upload/" + link.UploadID + "/"; link.UploadURL != want || !strings.Contains(link.Command, want) {
		t.Fatalf("upload link = %+v, want %s", link, want)
	}
	if got := call("send_file", map[string]any{"room": "Plain chat", "upload_id": link.UploadID}, true); !strings.Contains(got, "no file has been uploaded") {
		t.Fatalf("sending before the upload: %s", got)
	}

	h := uploadHandler(&app.uploads)
	path := strings.TrimPrefix(link.UploadURL, "https://mcp.example.test")
	if w := put(t, h, path+"kartka%20%C5%9Bwi%C4%85teczna.jpg", bytes.NewReader(jpeg)); w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if w := put(t, h, path+"other.jpg", bytes.NewReader(jpeg)); w.Code != http.StatusConflict {
		t.Fatalf("second upload to the same link: %d, want 409", w.Code)
	}

	for range 2 { // the stored file must survive being encrypted
		call("send_file", map[string]any{"room": "Secret chat", "upload_id": link.UploadID}, false)
		if sent.File == nil {
			t.Fatal("the file was sent unencrypted to an encrypted room")
		}
		if got, err := sent.File.Decrypt(media); err != nil || !bytes.Equal(got, jpeg) {
			t.Fatalf("decrypted file differs from the original (%v)", err)
		}
	}
	call("send_file", map[string]any{"room": "Plain chat", "upload_id": link.UploadID, "caption": "Wesołych Świąt"}, false)
	if !bytes.Equal(media, jpeg) {
		t.Fatal("the sent file differs from the original")
	}
	if sent.MsgType != event.MsgImage || sent.FileName != "kartka świąteczna.jpg" || sent.Body != "Wesołych Świąt" || sent.Info.MimeType != "image/jpeg" {
		t.Fatalf("sent message = %+v, info = %+v", sent, sent.Info)
	}
}

func TestUploadRejects(t *testing.T) {
	u := &uploads{}
	h := uploadHandler(u)
	id, err := u.create()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		id   string
		body io.Reader
		size int64
		want int
	}{
		"unknown link": {"nope", strings.NewReader("x"), 1, http.StatusNotFound},
		"empty file":   {id, strings.NewReader(""), 0, http.StatusBadRequest},
		"no length":    {id, strings.NewReader("x"), -1, http.StatusLengthRequired},
		"too large":    {id, strings.NewReader("x"), maxUploadBytes + 1, http.StatusRequestEntityTooLarge},
		"interrupted":  {id, strings.NewReader("x"), 100, http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodPut, "/upload/"+tc.id, tc.body)
		r.ContentLength = tc.size
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.want)
		}
	}
	if u.held != 0 {
		t.Fatalf("failed uploads still hold %d bytes", u.held)
	}
	if w := put(t, h, "/upload/"+id, strings.NewReader("x")); w.Code != http.StatusCreated {
		t.Fatalf("a link must still work after failed attempts: %d", w.Code)
	}
	// Uploads can only be written over HTTP, never read.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/upload/"+id, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d, want 405", w.Code)
	}
}

func TestUploadLimits(t *testing.T) {
	u := &uploads{}
	begin := func() (string, int) {
		t.Helper()
		id, err := u.create()
		if err != nil {
			t.Fatal(err)
		}
		status, _ := u.begin(id, maxUploadBytes)
		return id, status
	}
	first, _ := begin()
	second, _ := begin()
	if _, status := begin(); status != http.StatusServiceUnavailable {
		t.Fatalf("upload beyond the memory limit: %d, want 503", status)
	}
	u.finish(first, []byte("x"), "", "", nil)
	u.markSent(first)
	if _, status := begin(); status != 0 {
		t.Fatalf("a sent file must make room for a new one: %d", status)
	}
	if _, _, _, err := u.get(first); err == nil {
		t.Fatal("the sent file should be gone")
	}
	u.remove(second) // as the timer does
	if u.held != maxUploadBytes {
		t.Fatalf("held = %d, want %d", u.held, maxUploadBytes)
	}
	if u.finish(second, []byte("x"), "", "", nil) {
		t.Fatal("an upload that ends after the link expired must be refused")
	}
	for len(u.files) < maxUploadLinks {
		if _, err := u.create(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := u.create(); err == nil {
		t.Fatal("the number of open links must be limited")
	}
}

func TestUploadHintsFollowEnabledTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	for _, enabled := range []bool{true, false} {
		cfg := Config{EnabledTools: map[string]struct{}{"send_file": {}}}
		if enabled {
			cfg.EnabledTools["create_upload"] = struct{}{}
		}
		app := enabledToolsTestApp(t, cfg)
		app.rooms.rooms[allowedRoom] = &RoomInfo{ID: allowedRoom, Name: "Allowed chat", joined: true}
		session, call := connectTestTools(ctx, t, app)
		texts := []string{
			session.InitializeResult().Instructions,
			call("send_file", map[string]any{"room": allowedRoom.String(), "url": "http://127.0.0.1:1/photo.jpg"}, true),
		}
		for _, text := range texts {
			if strings.Contains(text, "create_upload") != enabled {
				t.Errorf("create_upload enabled = %v, but the text says: %s", enabled, text)
			}
		}
	}
}
