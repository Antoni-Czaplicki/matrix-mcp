package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func testRoomCache() *RoomCache {
	return &RoomCache{rooms: map[id.RoomID]*RoomInfo{}, invites: map[id.RoomID]bool{}, loading: map[id.RoomID]bool{}}
}

// stateServer serves /rooms/{id}/state with the current room name. Requests
// block while gate is non-nil and not closed.
type stateServer struct {
	name     atomic.Value
	requests atomic.Int32
	gate     chan struct{}
}

func (s *stateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	if s.gate != nil {
		<-s.gate
	}
	_ = json.NewEncoder(w).Encode([]map[string]any{
		{"type": "m.room.name", "state_key": "", "sender": "@me:x", "event_id": "$n", "room_id": "!r:x", "content": map[string]any{"name": s.name.Load().(string)}},
		{"type": "m.room.member", "state_key": "@me:x", "sender": "@me:x", "event_id": "$m", "room_id": "!r:x", "content": map[string]any{"membership": "join"}},
	})
}

func testReloadCache(t *testing.T, srv *stateServer) (*RoomCache, id.RoomID) {
	t.Helper()
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	cli, err := mautrix.NewClient(hs.URL, "@me:x", "token")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{cli: cli, log: zerolog.Nop()}
	app.ready.Store(true)
	rc := &RoomCache{
		app: app, rooms: map[id.RoomID]*RoomInfo{}, invites: map[id.RoomID]bool{}, loading: map[id.RoomID]bool{},
		loadSem: make(chan struct{}, 4), act: map[id.RoomID]*activity{}, reloading: map[id.RoomID]bool{},
	}
	room := id.RoomID("!r:x")
	rc.rooms[room] = &RoomInfo{ID: room, Name: "Old name"}
	return rc, room
}

func waitForName(t *testing.T, rc *RoomCache, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if list := rc.List(); len(list) == 1 && list[0].Name == want && !list[0].dirty {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("room name = %q, want %q", rc.List()[0].Name, want)
}

func TestMarkDirtyReloadsInBackground(t *testing.T) {
	srv := &stateServer{}
	srv.name.Store("New name")
	rc, room := testReloadCache(t, srv)
	rc.MarkDirty(context.Background(), room)
	waitForName(t, rc, "New name")
}

func TestMarkDirtyCoalescesAndKeepsLastChange(t *testing.T) {
	srv := &stateServer{gate: make(chan struct{})}
	srv.name.Store("First")
	rc, room := testReloadCache(t, srv)
	ctx := context.Background()
	rc.MarkDirty(ctx, room)
	for srv.requests.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	// Changes while the first reload is in flight: one more load, not one per change.
	srv.name.Store("Second")
	for i := 0; i < 5; i++ {
		rc.MarkDirty(ctx, room)
	}
	close(srv.gate)
	waitForName(t, rc, "Second")
	if n := srv.requests.Load(); n != 2 {
		t.Fatalf("state requests = %d, want 2", n)
	}
}

func TestMarkDirtyBeforeReadyOnlyMarks(t *testing.T) {
	srv := &stateServer{}
	srv.name.Store("New name")
	rc, room := testReloadCache(t, srv)
	rc.app.ready.Store(false)
	rc.MarkDirty(context.Background(), room)
	time.Sleep(50 * time.Millisecond)
	if srv.requests.Load() != 0 || !rc.rooms[room].dirty {
		t.Fatal("before ready a room is only marked dirty")
	}
	rc.ReloadDirty(context.Background())
	waitForName(t, rc, "New name")
}

func TestStateAffectsRoomInfo(t *testing.T) {
	for _, typ := range []event.Type{event.StateRoomName, event.StateMember, event.StateBridge, event.StateEncryption} {
		if !stateAffectsRoomInfo(typ) {
			t.Errorf("%s should mark the room dirty", typ.Type)
		}
	}
	for _, typ := range []event.Type{event.StatePowerLevels, event.StateRoomAvatar, event.StateJoinRules, event.StateHistoryVisibility} {
		if stateAffectsRoomInfo(typ) {
			t.Errorf("%s should not mark the room dirty", typ.Type)
		}
	}
}

func TestNoteJoinedClearsInviteAndRequestsLoad(t *testing.T) {
	rc := testRoomCache()
	room := id.RoomID("!new:example.com")
	rc.AddInvite(room)
	if got := rc.Invites(); len(got) != 1 {
		t.Fatalf("invites = %v, want the room", got)
	}
	if !rc.NoteJoined(room, true) {
		t.Fatal("a newly joined room should be loaded")
	}
	if got := rc.Invites(); len(got) != 0 {
		t.Fatalf("invites = %v, want none after joining", got)
	}
	if rc.NoteJoined(room, true) {
		t.Fatal("a room already loading should not be loaded twice")
	}
	rc.FinishLoading(room)
	if !rc.NoteJoined(room, true) {
		t.Fatal("a failed load should be retried on the next sync")
	}
}

func TestNoteJoinedKnownRoomAndStartup(t *testing.T) {
	rc := testRoomCache()
	known, starting := id.RoomID("!known:example.com"), id.RoomID("!starting:example.com")
	rc.rooms[known] = &RoomInfo{ID: known}
	if rc.NoteJoined(known, true) {
		t.Fatal("a known room should not be reloaded")
	}
	rc.AddInvite(starting)
	if rc.NoteJoined(starting, false) {
		t.Fatal("startup leaves loading to LoadAll")
	}
	if got := rc.Invites(); len(got) != 0 {
		t.Fatalf("invites = %v, want the invite cleared during startup too", got)
	}
}

func TestClassifyRoom(t *testing.T) {
	cases := []struct {
		name   string
		others int
		hasBot bool
		ghosts int
		portal bool
		want   string
	}{
		{"management room", 1, true, 0, false, "bridge_bot"},
		{"bridged channel with only the bot", 1, true, 0, true, "group"},
		{"bridged dm", 2, true, 1, true, "dm"},
		{"native dm", 1, false, 0, false, "dm"},
		{"group", 5, true, 4, true, "group"},
	}
	for _, c := range cases {
		if got := classifyRoom(c.others, c.hasBot, c.ghosts, c.portal); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
