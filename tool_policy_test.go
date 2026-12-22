package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

func TestParseEnabledTools(t *testing.T) {
	for _, raw := range []string{"", "  "} {
		if enabled, err := parseEnabledTools(raw); err != nil || enabled != nil {
			t.Fatalf("parseEnabledTools(%q) = %v, %v, want every tool", raw, enabled, err)
		}
	}
	for _, raw := range []string{",", "status,", "status,,send_message"} {
		if _, err := parseEnabledTools(raw); err == nil {
			t.Fatalf("parseEnabledTools(%q) should fail", raw)
		}
	}
}

func TestEnabledToolsMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	enabled, err := parseEnabledTools("send_message, read_messages,wait_for_messages")
	if err != nil {
		t.Fatal(err)
	}
	session, _ := connectTestTools(ctx, t, &App{cfg: Config{EnabledTools: enabled}})

	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"read_messages", "send_message", "wait_for_messages"}; !slices.Equal(names, want) {
		t.Fatalf("listed tools = %v, want %v", names, want)
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_file", Arguments: map[string]any{}}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("calling a disabled tool: %v, want unknown tool", err)
	}
	instructions := session.InitializeResult().Instructions
	if strings.Contains(instructions, "list_rooms") || !strings.Contains(instructions, "Messages you send") {
		t.Fatalf("instructions don't match the enabled tools:\n%s", instructions)
	}
}

func enabledToolsTestApp(t *testing.T, cfg Config) *App {
	t.Helper()
	app := &App{cfg: cfg, store: testStore(t), log: zerolog.Nop()}
	app.rooms = NewRoomCache(app)
	app.ready.Store(true)
	return app
}

func TestUnknownRoomHintMatchesListRoomsAvailability(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	for _, tc := range []struct {
		name    string
		cfg     Config
		want    string
		notWant string
	}{
		{"list_rooms available", Config{}, "use list_rooms to find it", "pass the room ID or alias"},
		{"list_rooms disabled", Config{EnabledTools: map[string]struct{}{"get_room": {}}}, "pass the room ID or alias instead", "list_rooms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, call := connectTestTools(ctx, t, enabledToolsTestApp(t, tc.cfg))
			got := call("get_room", map[string]any{"room": "No such room"}, true)
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.notWant) {
				t.Fatalf("unknown room error = %q, want %q without %q", got, tc.want, tc.notWant)
			}
		})
	}
}

func TestDownloadMediaRawEventRequiresDecryptEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	raw := map[string]any{
		"type": "m.room.message", "room_id": allowedRoom.String(), "event_id": "$raw",
		"sender": "@alice:example.test", "origin_server_ts": 1,
		"content": map[string]any{"msgtype": "m.text", "body": "plain"},
	}
	call := func(cfg Config) string {
		t.Helper()
		app := enabledToolsTestApp(t, cfg)
		app.rooms.rooms[allowedRoom] = &RoomInfo{ID: allowedRoom, Name: "Allowed chat", joined: true}
		_, call := connectTestTools(ctx, t, app)
		return call("download_media", map[string]any{"room": allowedRoom.String(), "message_id": "$raw", "event": raw}, true)
	}

	if got := call(Config{EnabledTools: map[string]struct{}{"download_media": {}}}); !strings.Contains(got, "decrypt_events") {
		t.Fatalf("raw event without decrypt_events: %s", got)
	}
	// With decrypt_events offered the raw path runs; a plain text event then fails only for having no attachment.
	if got := call(Config{EnabledTools: map[string]struct{}{"download_media": {}, "decrypt_events": {}}}); !strings.Contains(got, "message has no attachment") {
		t.Fatalf("raw event with decrypt_events: %s", got)
	}
	if got := call(Config{ExcludedRoomIDs: roomExclusions{excludedRoom: {}}}); !strings.Contains(got, errRawEventPolicy.Error()) {
		t.Fatalf("raw event with room exclusions: %s", got)
	}
}

func TestRealPeopleWarningForDeliveringTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	const warning = "Messages you send are delivered to real people"
	for _, name := range []string{"send_message", "send_reaction", "edit_message", "delete_message", "mark_read", "send_file", "bridge_command", "matrix_api"} {
		t.Run(name, func(t *testing.T) {
			session, _ := connectTestTools(ctx, t, &App{cfg: Config{EnabledTools: map[string]struct{}{name: {}}}})
			instructions := session.InitializeResult().Instructions
			if !strings.Contains(instructions, warning) {
				t.Fatalf("instructions without the real-people warning:\n%s", instructions)
			}
			if name != "send_message" && strings.Contains(instructions, "send_message") {
				t.Fatalf("instructions name unavailable send_message:\n%s", instructions)
			}
		})
	}
	for _, name := range []string{"list_rooms", "read_messages"} {
		t.Run(name+" alone has no warning", func(t *testing.T) {
			session, _ := connectTestTools(ctx, t, &App{cfg: Config{EnabledTools: map[string]struct{}{name: {}}}})
			if instructions := session.InitializeResult().Instructions; strings.Contains(instructions, warning) {
				t.Fatalf("read-only tool kept the real-people warning:\n%s", instructions)
			}
		})
	}
}

func TestCheckEnabledToolsEmpty(t *testing.T) {
	if cfg := (Config{EnabledTools: map[string]struct{}{}}); !cfg.toolAvailable("status") {
		t.Error("empty EnabledTools should offer every tool")
	}
	for name, cfg := range map[string]Config{
		"nil":                   {},
		"empty":                 {EnabledTools: map[string]struct{}{}},
		"nil with exclusions":   {ExcludedRoomIDs: roomExclusions{excludedRoom: {}}},
		"empty with exclusions": {EnabledTools: map[string]struct{}{}, ExcludedRoomIDs: roomExclusions{excludedRoom: {}}},
	} {
		if err := checkEnabledTools(cfg); err != nil {
			t.Errorf("%s: checkEnabledTools = %v, want nil", name, err)
		}
	}
}

func TestToolDescriptionsMatchAvailability(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	for _, tc := range []struct{ enabled, tool, absent string }{
		{"list_rooms", "list_rooms", "search_messages"},
		{"search_messages", "search_messages", "backfill_room"},
		{"backfill_room", "backfill_room", "search_messages"},
		{"decrypt_events", "decrypt_events", "download_media"},
	} {
		session, _ := connectTestTools(ctx, t, &App{cfg: Config{EnabledTools: map[string]struct{}{tc.enabled: {}}}})
		res, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Tools) != 1 || strings.Contains(res.Tools[0].Description, tc.absent) {
			t.Fatalf("%s alone: description advertises %s: %q", tc.enabled, tc.absent, res.Tools[0].Description)
		}
	}
	session, _ := connectTestTools(ctx, t, &App{})
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "list_rooms" && !strings.Contains(tool.Description, "use search_messages") {
			t.Fatalf("default list_rooms description changed: %q", tool.Description)
		}
		if tool.Name == "decrypt_events" && !strings.Contains(tool.Description, "download_media") {
			t.Fatalf("default decrypt_events description changed: %q", tool.Description)
		}
	}
}

func TestEnabledToolsUnavailable(t *testing.T) {
	t.Setenv("ENABLED_TOOLS", "status,send_mesage,matrix_api")
	t.Setenv("EXCLUDED_ROOM_IDS", excludedRoom.String())
	_, err := loadConfig()
	if err == nil || !strings.HasSuffix(err.Error(), ": matrix_api, send_mesage") {
		t.Fatalf("error = %v, want both unavailable tools", err)
	}
}
