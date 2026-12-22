package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func parseEnabledTools(raw string) (map[string]struct{}, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	enabled := make(map[string]struct{})
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, errors.New("ENABLED_TOOLS contains an empty tool name")
		}
		enabled[name] = struct{}{}
	}
	return enabled, nil
}

// whenAvailable returns text only when the named tool is available, so tool
// descriptions don't advertise tools clients can't call.
func (cfg Config) whenAvailable(tool, text string) string {
	if cfg.toolAvailable(tool) {
		return text
	}
	return ""
}

// toolAvailable reports whether the configuration lets clients see and call a tool. Empty means every tool.
func (cfg Config) toolAvailable(name string) bool {
	if len(cfg.ExcludedRoomIDs) > 0 {
		switch name {
		case "bridge_command", "matrix_api", "decrypt_events":
			return false
		}
	}
	if len(cfg.EnabledTools) == 0 {
		return true
	}
	_, enabled := cfg.EnabledTools[name]
	return enabled
}

// instructionLines are left out when a tool they mention is unavailable. A
// line with any set is shown when any listed tool is available instead: the
// real-people warning covers every tool that delivers content, a reaction, a
// redaction, a read receipt, a file or a bridge command to other people,
// and matrix_api, which can send arbitrary Matrix events.
var instructionLines = []struct {
	text  string
	tools []string
	any   bool
}{
	{text: "- Rooms can be referenced by room ID (!abc:server), alias (#name:server) or a unique part of their name."},
	{text: "- Start with list_rooms (sorted by recent activity) or search_messages, then read_messages for a room.", tools: []string{"list_rooms", "search_messages", "read_messages"}},
	{text: "- list_rooms only matches room names. To find a chat by what someone said, use search_messages.", tools: []string{"list_rooms", "search_messages"}},
	{text: "- Use list_rooms with awaiting_reply for chats the user has not answered yet.", tools: []string{"list_rooms"}},
	{text: "- Messages are identified by message_id; pass it to get_message_context, send_message reply_to, send_reaction, download_media.", tools: []string{"get_message_context", "send_message", "send_reaction", "download_media"}},
	{text: "- Messages you send are delivered to real people on the bridged networks. Only send when the user asked for it.", tools: []string{"send_message", "send_reaction", "edit_message", "delete_message", "mark_read", "send_file", "bridge_command", "matrix_api"}, any: true},
	{text: "- Use bridge_command to talk to a bridge bot (e.g. network \"messenger\", command \"help\", \"list-logins\", \"start-chat <id>\").", tools: []string{"bridge_command"}},
}

func serverInstructions(cfg Config) string {
	lines := []string{fmt.Sprintf("Access to the user's Matrix account (%s), including chats bridged from Messenger, Instagram, WhatsApp, Discord, iMessage and other networks.", cfg.UserID)}
	for _, line := range instructionLines {
		available := !slices.ContainsFunc(line.tools, func(name string) bool { return !cfg.toolAvailable(name) })
		if line.any {
			available = slices.ContainsFunc(line.tools, cfg.toolAvailable)
		}
		if available {
			lines = append(lines, line.text)
		}
	}
	return strings.Join(lines, "\n")
}

// newMCPServer registers the tools that the configuration makes available.
func newMCPServer(app *App) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "matrix-mcp", Title: "Matrix", Version: version}, &mcp.ServerOptions{
		Instructions: serverInstructions(app.cfg),
	})
	registerTools(server, app)
	return server
}

// checkEnabledTools fails if ENABLED_TOOLS names a tool that doesn't exist or
// that room exclusions turn off. It registers the tools on a server that is never
// used, so it needs no Matrix login and no separate list of tool names.
func checkEnabledTools(cfg Config) error {
	if len(cfg.EnabledTools) == 0 {
		return nil
	}
	app := &App{cfg: cfg}
	newMCPServer(app)
	var unavailable []string
	for name := range cfg.EnabledTools {
		if !slices.Contains(app.toolNames, name) {
			unavailable = append(unavailable, name)
		}
	}
	if len(unavailable) == 0 {
		return nil
	}
	slices.Sort(unavailable)
	return fmt.Errorf("ENABLED_TOOLS contains tools that don't exist or that EXCLUDED_ROOM_IDS turns off: %s", strings.Join(unavailable, ", "))
}
