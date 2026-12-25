package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/id"
)

const sessionKey = "matrix_session"

// savedSession is the Matrix session of an earlier password login.
type savedSession struct {
	UserID      id.UserID   `json:"user_id"`
	DeviceID    id.DeviceID `json:"device_id"`
	AccessToken string      `json:"access_token"`
}

// sessionCipher encrypts the saved session, since the database may be plaintext.
func sessionCipher(pickleKey string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, []byte(pickleKey), nil, "matrix-mcp saved session", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Store) SaveSession(ctx context.Context, pickleKey string, session savedSession) error {
	aead, err := sessionCipher(pickleKey)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(session)
	if err != nil {
		return err
	}
	return s.SetKV(ctx, sessionKey, base64.StdEncoding.EncodeToString(aead.Seal(nil, nil, plain, nil)))
}

// LoadSession returns the saved session, or nil if there is none that can be read.
func (s *Store) LoadSession(ctx context.Context, pickleKey string) (*savedSession, error) {
	value, err := s.GetKV(ctx, sessionKey)
	if err != nil || value == "" {
		return nil, err
	}
	aead, err := sessionCipher(pickleKey)
	if err != nil {
		return nil, err
	}
	sealed, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, nil
	}
	plain, err := aead.Open(nil, nil, sealed, nil)
	if err != nil {
		return nil, nil
	}
	var session savedSession
	if json.Unmarshal(plain, &session) != nil || session.AccessToken == "" {
		return nil, nil
	}
	return &session, nil
}

func newCryptoStore(ctx context.Context, db *dbutil.Database, device id.DeviceID, pickleKey string) (*crypto.SQLCryptoStore, error) {
	cs := crypto.NewSQLCryptoStore(db, dbutil.NoopLogger, "", device, []byte(pickleKey))
	return cs, cs.DB.Upgrade(ctx)
}

// passwordLogin signs the client in, reusing the session of an earlier start
// while the homeserver still accepts it. Logging in on every start runs into
// login rate limits, and a login that fails halfway can remove the device.
func passwordLogin(ctx context.Context, cli *mautrix.Client, store *Store, cfg Config, log zerolog.Logger) error {
	userID := id.UserID(cfg.UserID)
	cs, err := newCryptoStore(ctx, store.db, "", cfg.PickleKey)
	if err != nil {
		return fmt.Errorf("open crypto store: %w", err)
	}
	device, err := cs.FindDeviceID(ctx)
	if err != nil {
		return fmt.Errorf("find existing device: %w", err)
	}
	session, err := store.LoadSession(ctx, cfg.PickleKey)
	if err != nil {
		return fmt.Errorf("load saved session: %w", err)
	}
	if session != nil && session.UserID == userID && (device == "" || session.DeviceID == device) {
		cli.AccessToken = session.AccessToken
		who, err := cli.Whoami(ctx)
		if err == nil && who.UserID == session.UserID && who.DeviceID == session.DeviceID {
			cli.UserID, cli.DeviceID = who.UserID, who.DeviceID
			return nil
		}
		// Only a rejected token justifies a new login. The homeserver being
		// down says nothing about the session.
		if err != nil && !errors.Is(err, mautrix.MUnknownToken) {
			return fmt.Errorf("check saved session: %w", err)
		}
		cli.AccessToken = ""
		log.Warn().Msg("saved Matrix session is no longer valid, logging in again")
	}
	localpart, _, err := userID.Parse()
	if err != nil {
		return fmt.Errorf("invalid MATRIX_USER_ID: %w", err)
	}
	resp, err := cli.Login(ctx, &mautrix.ReqLogin{
		Type:                     mautrix.AuthTypePassword,
		Identifier:               mautrix.UserIdentifier{Type: mautrix.IdentifierTypeUser, User: localpart},
		Password:                 cfg.Password,
		DeviceID:                 device,
		InitialDeviceDisplayName: cfg.DeviceName,
		StoreCredentials:         true,
	})
	if err != nil {
		return err
	}
	if err = store.SaveSession(ctx, cfg.PickleKey, savedSession{resp.UserID, resp.DeviceID, resp.AccessToken}); err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	return nil
}

// reconcileDeviceKeys makes the crypto store agree with the homeserver about
// whether this device's keys are published. The homeserver drops them when it
// removes the device, and an interrupted first upload leaves them published but
// not marked as such. The crypto helper refuses to start in both cases.
func reconcileDeviceKeys(ctx context.Context, cli *mautrix.Client, store *Store, pickleKey string, log zerolog.Logger) error {
	cs, err := newCryptoStore(ctx, store.db, cli.DeviceID, pickleKey)
	if err != nil {
		return fmt.Errorf("open crypto store: %w", err)
	}
	stored, err := cs.FindDeviceID(ctx)
	if err != nil {
		return fmt.Errorf("find existing device: %w", err)
	}
	if stored != cli.DeviceID {
		return nil // new store, or a mismatch the crypto helper reports
	}
	account, err := cs.GetAccount(ctx)
	if err != nil {
		return fmt.Errorf("load device keys: %w", err)
	}
	resp, err := cli.QueryKeys(ctx, &mautrix.ReqQueryKeys{
		DeviceKeys: map[id.UserID]mautrix.DeviceIDList{cli.UserID: {cli.DeviceID}},
	})
	if err != nil {
		return fmt.Errorf("query own device keys: %w", err)
	}
	published := resp.DeviceKeys[cli.UserID][cli.DeviceID].Keys
	switch {
	case account.Shared && len(published) == 0:
		// Publishing the same keys again keeps the device identity and every
		// stored session. Only the cross-signature has to be made again.
		log.Warn().Stringer("device_id", cli.DeviceID).Msg("device keys are missing on the homeserver, publishing them again")
		if err = store.SetKV(ctx, "verified_device", ""); err != nil {
			return err
		}
		account.Shared = false
	case !account.Shared && len(published) > 0 && published.GetEd25519(cli.DeviceID) == account.SigningKey():
		account.Shared = true
	default:
		return nil
	}
	return cs.PutAccount(ctx, account)
}
