package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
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
// block while their gate (gates[idx] if present, else gate) is open.
type stateServer struct {
	name     atomic.Value
	requests atomic.Int32
	fail     atomic.Bool
	started  chan struct{}
	gate     chan struct{}
	gates    []chan struct{}
}

func (s *stateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := s.name.Load().(string)
	shouldFail := s.fail.Load()
	idx := int(s.requests.Add(1)) - 1
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	gate := s.gate
	if idx < len(s.gates) {
		gate = s.gates[idx]
	}
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	if shouldFail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode([]map[string]any{
		{"type": "m.room.name", "state_key": "", "sender": "@me:x", "event_id": "$n", "room_id": "!r:x", "content": map[string]any{"name": name}},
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
		dirtyGen: map[id.RoomID]uint64{}, loadedGen: map[id.RoomID]uint64{}, leaveGen: map[id.RoomID]uint64{},
	}
	room := id.RoomID("!r:x")
	rc.rooms[room] = &RoomInfo{ID: room, Name: "Old name"}
	return rc, room
}

func newGate(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

func waitForSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for state request")
	}
}

func waitForReloadIdle(t *testing.T, rc *RoomCache) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rc.mu.RLock()
		idle := len(rc.reloading) == 0
		rc.mu.RUnlock()
		if idle {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for background reload to finish")
}

func waitForName(t *testing.T, rc *RoomCache, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rc.mu.RLock()
		done := len(rc.rooms) == 1 && len(rc.reloading) == 0
		if done {
			for _, r := range rc.rooms {
				done = r.Name == want && !r.dirty
			}
		}
		rc.mu.RUnlock()
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	list := rc.List()
	got := ""
	if len(list) > 0 {
		got = list[0].Name
	}
	t.Fatalf("room name = %q, want %q", got, want)
}

func TestMarkDirtyReloadsInBackground(t *testing.T) {
	srv := &stateServer{}
	srv.name.Store("New name")
	rc, room := testReloadCache(t, srv)
	rc.MarkDirty(context.Background(), room)
	waitForName(t, rc, "New name")
}

func TestMarkDirtyCoalescesAndKeepsLastChange(t *testing.T) {
	srv := &stateServer{started: make(chan struct{}, 2)}
	srv.name.Store("First")
	rc, room := testReloadCache(t, srv)
	gate, release := newGate(t)
	srv.gate = gate
	ctx := context.Background()
	rc.MarkDirty(ctx, room)
	waitForSignal(t, srv.started)
	// Changes while the first reload is in flight: one more load, not one per change.
	srv.name.Store("Second")
	for i := 0; i < 5; i++ {
		rc.MarkDirty(ctx, room)
	}
	release()
	waitForName(t, rc, "Second")
	if n := srv.requests.Load(); n != 2 {
		t.Fatalf("state requests = %d, want 2", n)
	}
}

func TestForgetDuringReloadDoesNotResurrectRoom(t *testing.T) {
	srv := &stateServer{started: make(chan struct{}, 1)}
	srv.name.Store("New name")
	rc, room := testReloadCache(t, srv)
	gate, release := newGate(t)
	srv.gate = gate
	rc.MarkDirty(context.Background(), room)
	waitForSignal(t, srv.started)
	rc.Forget(room)
	release()
	waitForReloadIdle(t, rc)
	if got := rc.List(); len(got) != 0 {
		t.Fatalf("left room was restored by in-flight reload: %+v", got)
	}
}

func TestMarkDirtyDuringInFlightLoadNotLost(t *testing.T) {
	for _, workerFirst := range []bool{false, true} {
		name := "get_finishes_first"
		if workerFirst {
			name = "worker_finishes_first"
		}
		t.Run(name, func(t *testing.T) {
			srv := &stateServer{started: make(chan struct{}, 2)}
			srv.name.Store("First")
			rc, room := testReloadCache(t, srv)
			g1, release1 := newGate(t)
			g2, release2 := newGate(t)
			srv.gates = []chan struct{}{g1, g2}
			rc.rooms[room].dirty = true
			ctx := context.Background()
			done := make(chan error, 1)
			go func() {
				_, err := rc.Get(ctx, room)
				done <- err
			}()
			waitForSignal(t, srv.started)
			srv.name.Store("Second")
			rc.MarkDirty(ctx, room)
			waitForSignal(t, srv.started)
			if workerFirst {
				release2()
				waitForName(t, rc, "Second")
				release1()
			} else {
				release1()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for Get")
				}
				release2()
				waitForName(t, rc, "Second")
			}
			if workerFirst {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for Get")
				}
				// Stale Get must not overwrite the newer name.
				waitForName(t, rc, "Second")
			}
			if n := srv.requests.Load(); n != 2 {
				t.Fatalf("state requests = %d, want 2", n)
			}
		})
	}
}

func TestMarkDirtyDuringInitialJoinLoad(t *testing.T) {
	srv := &stateServer{started: make(chan struct{}, 2)}
	srv.name.Store("First")
	rc, room := testReloadCache(t, srv)
	delete(rc.rooms, room)
	gate, release := newGate(t)
	srv.gates = []chan struct{}{gate, nil}
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, err := rc.load(ctx, room, true)
		done <- err
	}()
	waitForSignal(t, srv.started)
	srv.name.Store("Second")
	rc.MarkDirty(ctx, room)
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial load")
	}
	waitForName(t, rc, "Second")
	if n := srv.requests.Load(); n != 2 {
		t.Fatalf("state requests = %d, want 2", n)
	}
}

func TestReloadFailureLeavesDirtyWithoutRetryLoop(t *testing.T) {
	srv := &stateServer{}
	srv.name.Store("Recovered")
	srv.fail.Store(true)
	rc, room := testReloadCache(t, srv)
	ctx := context.Background()
	rc.MarkDirty(ctx, room)
	waitForReloadIdle(t, rc)
	if n := srv.requests.Load(); n != 1 {
		t.Fatalf("state requests after failure = %d, want 1", n)
	}
	rc.mu.RLock()
	dirty := rc.rooms[room].dirty
	rc.mu.RUnlock()
	if !dirty {
		t.Fatal("failed reload should leave room dirty for Get")
	}
	srv.fail.Store(false)
	info, err := rc.Get(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "Recovered" || srv.requests.Load() != 2 {
		t.Fatalf("Get after recovery = %q (requests %d), want Recovered (2)", info.Name, srv.requests.Load())
	}
}

func TestReloadRetriesOnceWhenInvalidatedDuringFailure(t *testing.T) {
	srv := &stateServer{started: make(chan struct{}, 2)}
	srv.name.Store("Recovered")
	srv.fail.Store(true)
	rc, room := testReloadCache(t, srv)
	gate, release := newGate(t)
	srv.gates = []chan struct{}{gate, nil}
	ctx := context.Background()
	rc.MarkDirty(ctx, room)
	waitForSignal(t, srv.started)
	// A new change arrives while the failing reload is in flight; clear failure and release.
	srv.fail.Store(false)
	rc.MarkDirty(ctx, room)
	release()
	waitForName(t, rc, "Recovered")
	if n := srv.requests.Load(); n != 2 {
		t.Fatalf("state requests = %d, want 2", n)
	}
}

func TestLoadUpdatesEncryptionStateWithoutClobberingMembers(t *testing.T) {
	ctx := context.Background()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"type": "m.room.name", "state_key": "", "sender": "@me:x", "event_id": "$n", "room_id": "!enc:x", "content": map[string]any{"name": "Secret"}},
			{"type": "m.room.encryption", "state_key": "", "sender": "@me:x", "event_id": "$e", "room_id": "!enc:x", "content": map[string]any{"algorithm": "m.megolm.v1.aes-sha2"}},
			{"type": "m.room.member", "state_key": "@alice:x", "sender": "@alice:x", "event_id": "$m1", "room_id": "!enc:x", "content": map[string]any{"membership": "join", "displayname": "Old Alice"}},
			{"type": "m.room.member", "state_key": "@bob:x", "sender": "@bob:x", "event_id": "$m2", "room_id": "!enc:x", "content": map[string]any{"membership": "join", "displayname": "Bob"}},
			{"type": "m.room.member", "state_key": "@departed:x", "sender": "@departed:x", "event_id": "$m3", "room_id": "!enc:x", "content": map[string]any{"membership": "leave", "displayname": "Departed"}},
		})
	}))
	t.Cleanup(hs.Close)
	cli, err := mautrix.NewClient(hs.URL, "@me:x", "token")
	if err != nil {
		t.Fatal(err)
	}
	stateStore := mautrix.NewMemoryStateStore()
	cli.StateStore = stateStore
	room := id.RoomID("!enc:x")
	// Simulate /sync already having a newer profile for Alice, and a stale join row for a departed member.
	_ = stateStore.SetMember(ctx, room, "@alice:x", &event.MemberEventContent{Membership: event.MembershipJoin, Displayname: "Synced Alice"})
	_ = stateStore.SetMember(ctx, room, "@departed:x", &event.MemberEventContent{Membership: event.MembershipJoin, Displayname: "Departed"})
	app := &App{cli: cli, log: zerolog.Nop()}
	app.ready.Store(true)
	rc := &RoomCache{
		app: app, rooms: map[id.RoomID]*RoomInfo{}, invites: map[id.RoomID]bool{}, loading: map[id.RoomID]bool{},
		loadSem: make(chan struct{}, 4), act: map[id.RoomID]*activity{}, reloading: map[id.RoomID]bool{},
		dirtyGen: map[id.RoomID]uint64{}, loadedGen: map[id.RoomID]uint64{}, leaveGen: map[id.RoomID]uint64{},
	}

	// First Get on an uncached room (e.g. join_room before /sync) must record
	// m.room.encryption, seed missing recipients, and update membership changes
	// (like departed members) without overwriting synced display names.
	info, err := rc.Get(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Encrypted {
		t.Fatal("RoomInfo.Encrypted = false, want true")
	}
	if enc, err := stateStore.IsEncrypted(ctx, room); err != nil || !enc {
		t.Fatalf("StateStore.IsEncrypted = %v, %v; want true", enc, err)
	}
	if m, _ := stateStore.GetMember(ctx, room, "@alice:x"); m.Displayname != "Synced Alice" {
		t.Fatalf("Get overwrote synced Alice profile: %q", m.Displayname)
	}
	if m, _ := stateStore.TryGetMember(ctx, room, "@bob:x"); m == nil || m.Displayname != "Bob" {
		t.Fatalf("uncached Get did not seed missing Bob recipient: %+v", m)
	}
	if m, _ := stateStore.GetMember(ctx, room, "@departed:x"); m.Membership != event.MembershipLeave {
		t.Fatalf("uncached Get kept stale join membership for departed user: %+v", m)
	}

	// Subsequent dirty Get on an already-cached room must not touch member profiles.
	_ = stateStore.SetMember(ctx, room, "@bob:x", &event.MemberEventContent{Membership: event.MembershipJoin, Displayname: "Synced Bob"})
	rc.mu.Lock()
	rc.rooms[room].dirty = true
	rc.mu.Unlock()
	if _, err := rc.Get(ctx, room); err != nil {
		t.Fatal(err)
	}
	if m, _ := stateStore.GetMember(ctx, room, "@bob:x"); m.Displayname != "Synced Bob" {
		t.Fatalf("cached dirty Get overwrote synced Bob profile: %q", m.Displayname)
	}
}

func TestStaleUncachedLoadPreservesSyncedLeave(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{}, 2)
	var requests atomic.Int32
	var gate chan struct{}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := requests.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		if idx == 1 {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		membership := "join"
		if idx > 1 {
			membership = "leave"
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"type": "m.room.name", "state_key": "", "sender": "@me:x", "event_id": "$n", "room_id": "!r2:x", "content": map[string]any{"name": "Room"}},
			{"type": "m.room.member", "state_key": "@bob:x", "sender": "@bob:x", "event_id": "$m", "room_id": "!r2:x", "content": map[string]any{"membership": membership, "displayname": "Bob"}},
		})
	}))
	t.Cleanup(hs.Close)
	var release func()
	gate, release = newGate(t)

	cli, err := mautrix.NewClient(hs.URL, "@me:x", "token")
	if err != nil {
		t.Fatal(err)
	}
	stateStore := mautrix.NewMemoryStateStore()
	cli.StateStore = stateStore
	app := &App{cli: cli, log: zerolog.Nop()}
	app.ready.Store(true)
	rc := &RoomCache{
		app: app, rooms: map[id.RoomID]*RoomInfo{}, invites: map[id.RoomID]bool{}, loading: map[id.RoomID]bool{},
		loadSem: make(chan struct{}, 4), act: map[id.RoomID]*activity{}, reloading: map[id.RoomID]bool{},
		dirtyGen: map[id.RoomID]uint64{}, loadedGen: map[id.RoomID]uint64{}, leaveGen: map[id.RoomID]uint64{},
	}
	room := id.RoomID("!r2:x")
	done := make(chan error, 1)
	go func() {
		_, err := rc.Get(ctx, room)
		done <- err
	}()
	waitForSignal(t, started)
	// While the uncached /state fetch (carrying join) is in flight, /sync records Bob leaving.
	_ = stateStore.SetMember(ctx, room, "@bob:x", &event.MemberEventContent{Membership: event.MembershipLeave, Displayname: "Bob"})
	rc.MarkDirty(ctx, room)
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Get")
	}
	waitForReloadIdle(t, rc)
	if m, _ := stateStore.GetMember(ctx, room, "@bob:x"); m.Membership != event.MembershipLeave {
		t.Fatalf("stale uncached Get overwrote synced leave: %+v", m)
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
