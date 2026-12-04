package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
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

func parseBridgeBotUserIDs(raw string) (map[id.UserID]struct{}, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	bots := make(map[id.UserID]struct{})
	for i, entry := range strings.Split(raw, ",") {
		bot := id.UserID(strings.TrimSpace(entry))
		localpart, _, err := bot.Parse()
		if err != nil || localpart == "" ||
			strings.IndexFunc(bot.String(), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, fmt.Errorf("BRIDGE_BOT_USER_IDS entry %d must be a Matrix user ID", i+1)
		}
		bots[bot] = struct{}{}
	}
	return bots, nil
}

func parseBridgeCommandPrefixes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	prefixes := strings.Split(raw, ",")
	for i, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || strings.IndexFunc(prefix, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("BRIDGE_COMMAND_PREFIXES entry %d must be a non-empty prefix without control characters", i+1)
		}
		prefixes[i] = strings.ToLower(prefix)
	}
	return prefixes, nil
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
	events, err := app.cli.StateAsArray(ctx, target.id)
	if err != nil {
		return nil, err
	}
	state := make(mautrix.RoomStateMap)
	for _, evt := range events {
		if evt == nil || evt.StateKey == nil {
			return nil, errors.New("invalid live room state")
		}
		evt.RoomID = target.id
		if state[evt.Type] == nil {
			state[evt.Type] = make(map[string]*event.Event)
		}
		state[evt.Type][*evt.StateKey] = evt
	}
	room := app.rooms.roomInfo(target.id, state)
	if room.possibleBridgeManagement {
		return nil, errors.New("sending messages to bridge management rooms is disabled when room exclusions are configured")
	}
	// Megolm uses the state store for encryption and key recipients.
	if room.Encrypted && app.cli.StateStore != nil {
		if err := app.refreshSendCryptoState(ctx, room.ID, state); err != nil {
			return nil, err
		}
	}
	return room, nil
}

func (app *App) refreshSendCryptoState(ctx context.Context, roomID id.RoomID, state mautrix.RoomStateMap) error {
	store := app.cli.StateStore
	encryption := state[event.StateEncryption][""]
	if err := encryption.Content.ParseRaw(encryption.Type); err != nil {
		return fmt.Errorf("parse live room encryption state: %w", err)
	}
	if err := store.SetEncryptionEvent(ctx, roomID, encryption.Content.AsEncryption()); err != nil {
		return fmt.Errorf("update room encryption state: %w", err)
	}
	if visibility := state[event.StateHistoryVisibility][""]; visibility != nil {
		if err := visibility.Content.ParseRaw(visibility.Type); err != nil {
			return fmt.Errorf("parse live history visibility: %w", err)
		}
		if err := store.SetHistoryVisibility(ctx, roomID, visibility.Content.AsHistoryVisibility()); err != nil {
			return fmt.Errorf("update room history visibility: %w", err)
		}
	}
	cached, err := store.GetAllMembers(ctx, roomID)
	if err != nil {
		return fmt.Errorf("read cached encryption recipients: %w", err)
	}
	live := state[event.StateMember]
	changed := len(cached) != len(live)
	members := make([]*event.Event, 0, len(live))
	for userID, member := range live {
		content, ok := member.Content.Parsed.(*event.MemberEventContent)
		if !ok {
			return errors.New("invalid live room membership")
		}
		old := cached[id.UserID(userID)]
		if old == nil || old.Membership != content.Membership {
			changed = true
		}
		members = append(members, member)
	}
	if !changed {
		return nil
	}
	if err := store.ReplaceCachedMembers(ctx, roomID, members); err != nil {
		return fmt.Errorf("refresh encryption recipients: %w", err)
	}
	return nil
}

func (app *App) checkBridgeCommandText(room *RoomInfo, body string) error {
	if len(app.cfg.ExcludedRoomIDs) == 0 || !room.hasBridgeBot {
		return nil
	}
	body = strings.TrimSpace(stripReplyFallback(body))
	if strings.HasPrefix(body, "!") {
		return errBridgeCommandPolicy
	}
	body = strings.ToLower(body)
	for _, prefix := range app.cfg.BridgeCommandPrefixes {
		if strings.HasPrefix(body, prefix) {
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
	_, configured := app.cfg.BridgeBotUserIDs[user]
	return configured
}
