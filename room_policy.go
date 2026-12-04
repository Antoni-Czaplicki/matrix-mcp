package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/id"
)

// roomExclusions is built at startup and shared read-only by the room cache and store.
type roomExclusions map[id.RoomID]struct{}

var errExcludedRoom = errors.New("room is unavailable by policy")
var errBridgeCommandPolicy = errors.New("sending bridge command prefixes is disabled when room exclusions are configured")
var errRawEventPolicy = errors.New("caller-supplied raw events are disabled when room exclusions are configured")

func parseRoomExclusions(raw string) (roomExclusions, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	exclusions := make(roomExclusions)
	for i, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		opaque, hasSigil := strings.CutPrefix(value, "!")
		local, server, hasServer := strings.Cut(opaque, ":")
		if !hasSigil || local == "" || hasServer && server == "" ||
			strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, fmt.Errorf("EXCLUDED_ROOM_IDS entry %d must be a canonical Matrix room ID starting with !", i+1)
		}
		exclusions[id.RoomID(value)] = struct{}{}
	}
	return exclusions, nil
}

func (exclusions roomExclusions) contains(roomID id.RoomID) bool {
	_, excluded := exclusions[roomID]
	return excluded
}

func (exclusions roomExclusions) check(roomID id.RoomID) error {
	if exclusions.contains(roomID) {
		return errExcludedRoom
	}
	return nil
}

// resolveSendRoom refreshes live membership and bridge state before sending a message.
// The cache remains the source for name resolution.
func (app *App) resolveSendRoom(ctx context.Context, ref string) (*RoomInfo, error) {
	target, err := app.resolveRoomTarget(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(app.cfg.ExcludedRoomIDs) == 0 {
		return app.rooms.Get(ctx, target.id)
	}
	room, err := app.rooms.load(ctx, target.id)
	if err != nil {
		return nil, err
	}
	if room.possibleBridgeManagement {
		return nil, errors.New("sending messages to bridge management rooms is disabled when room exclusions are configured")
	}
	return room, nil
}

func (app *App) checkBridgeCommandText(room *RoomInfo, body string) error {
	if len(app.cfg.ExcludedRoomIDs) == 0 || !room.hasBridgeBot {
		return nil
	}
	body = strings.TrimSpace(stripReplyFallback(body))
	if strings.HasPrefix(body, "!") {
		return errBridgeCommandPolicy
	}
	for prefix := range strings.SplitSeq(app.cfg.BridgeCommandPrefixes, ",") {
		if prefix = strings.TrimSpace(prefix); prefix != "" && strings.HasPrefix(body, prefix) {
			return errBridgeCommandPolicy
		}
	}
	return nil
}

func (app *App) isBridgeBot(user id.UserID) bool {
	if _, known := networkOf(user); known {
		return true
	}
	local, _, _ := user.Parse()
	if local == "metabot" || local == "facebookbot" {
		return true
	}
	for bot := range strings.SplitSeq(app.cfg.BridgeBotUserIDs, ",") {
		if bot = strings.TrimSpace(bot); bot != "" && user == id.UserID(bot) {
			return true
		}
	}
	return false
}
