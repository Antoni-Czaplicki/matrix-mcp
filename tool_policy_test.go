package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

func TestEnabledToolsUnavailable(t *testing.T) {
	t.Setenv("ENABLED_TOOLS", "status,send_mesage,matrix_api")
	t.Setenv("EXCLUDED_ROOM_IDS", excludedRoom.String())
	_, err := loadConfig()
	if err == nil || !strings.HasSuffix(err.Error(), ": matrix_api, send_mesage") {
		t.Fatalf("error = %v, want both unavailable tools", err)
	}
}
