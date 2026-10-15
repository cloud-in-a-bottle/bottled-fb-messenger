// Package messenger runs mautrix-meta's Messenger connector inside a bridgev2 bridge whose "Matrix" side is the
// local message store, and turns what the web UI asks for into events for the bridge.
package messenger

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/connector"
	"go.mau.fi/util/dbutil"
	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/bridgeconfig"
	"maunium.net/go/mautrix/bridgev2/commands"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/events"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/files"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/localmx"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/store"
)

const (
	threadListPages     = 3
	threadListPageDelay = 15 * time.Second
)

// dbOwner marks the bridge database as this app's, so it isn't mistaken for another program's.
const dbOwner = "bottled-fb-messenger"

// Messenger's own limit for attachments is 25MB; this only bounds what the bridge will download.
const maxFileSize = 512 * 1024 * 1024

type Service struct {
	br     *bridgev2.Bridge
	meta   *connector.MetaConnector
	mx     *localmx.Connector
	store  *store.Store
	files  *files.Store
	broker *events.Broker
	log    zerolog.Logger

	loginMu sync.Mutex
	login   *pendingLogin
}

func bridgeConfig() *bridgeconfig.BridgeConfig {
	return &bridgeconfig.BridgeConfig{
		// Nothing typed in the UI should be taken as a bridge command.
		CommandPrefix: "\x00bridge-command",
		Permissions: bridgeconfig.PermissionConfig{
			localmx.ServerName: &bridgeconfig.PermissionLevelAdmin,
		},
		// Handle each remote event fully (including the store write) before acknowledging it.
		PortalEventBuffer: 0,
		// Kept to about what opening a chat in Messenger loads (one page), so a first sync of many chats isn't a
		// burst of history requests. Catch-up after downtime only asks for what was actually missed.
		Backfill: bridgeconfig.BackfillConfig{
			Enabled:            true,
			MaxInitialMessages: 20,
			MaxCatchupMessages: 200,
			Threads:            bridgeconfig.BackfillThreadsConfig{MaxInitialMessages: 0},
			// Off: working backwards through every chat's whole history is traffic no normal client makes, and a
			// likelier way to draw Meta's attention to the account. The bridge still records a backfill task per chat,
			// so turning this on later picks up every chat.
			Queue: bridgeconfig.BackfillQueueConfig{
				Enabled:    false,
				BatchSize:  100,
				BatchDelay: 20,
				MaxBatches: -1,
			},
		},
		// Logging out keeps the chats, so logging in again (eg after Meta ends the session) carries on with them.
		CleanupOnLogout: bridgeconfig.CleanupOnLogouts{Enabled: false},
		// A message sent during a brief disconnection waits for the reconnect rather than failing straight away.
		SendReconnectWait: 30 * time.Second,
	}
}

func New(bridgeDBPath string, st *store.Store, fs *files.Store, broker *events.Broker, log zerolog.Logger) (*Service, error) {
	db, err := dbutil.NewFromConfig(dbOwner, dbutil.Config{
		PoolConfig: dbutil.PoolConfig{
			Type:         "sqlite3-fk-wal",
			URI:          fmt.Sprintf("file:%s?_txlock=immediate", bridgeDBPath),
			MaxOpenConns: 5,
			MaxIdleConns: 1,
		},
	}, dbutil.ZeroLogger(log.With().Str("db_section", "bridge").Logger()))
	if err != nil {
		return nil, fmt.Errorf("failed to open bridge database: %w", err)
	}
	meta := &connector.MetaConnector{}
	if err = yaml.Unmarshal([]byte(connector.ExampleConfig), &meta.Config); err != nil {
		return nil, fmt.Errorf("failed to load connector defaults: %w", err)
	}
	// The connector pages through the whole inbox on first connect, one page every 2s by default. A few pages,
	// slowly, is closer to someone scrolling their chat list; older chats appear when there's activity in them, or
	// can be opened with New chat.
	meta.Config.ThreadBackfill.BatchCount = threadListPages
	meta.Config.ThreadBackfill.BatchDelay = threadListPageDelay
	mx := localmx.New(st, fs, broker, log.With().Str("component", "localmx").Logger())
	br := bridgev2.NewBridge("", db, log, bridgeConfig(), mx, meta, commands.NewProcessor)
	meta.SetMaxFileSize(maxFileSize)
	return &Service{br: br, meta: meta, mx: mx, store: st, files: fs, broker: broker, log: log}, nil
}

func (s *Service) Start(ctx context.Context) error {
	if err := s.br.Start(ctx); err != nil {
		return err
	}
	if login := s.currentLogin(ctx); login != nil {
		return s.recordSelf(ctx, login)
	}
	return nil
}

func (s *Service) Stop() {
	s.br.Stop()
}

func (s *Service) user(ctx context.Context) (*bridgev2.User, error) {
	user, err := s.br.GetUserByMXID(ctx, localmx.OwnerMXID)
	if err != nil {
		return nil, err
	} else if user == nil {
		return nil, fmt.Errorf("bridge refused the owner user")
	}
	return user, nil
}

// currentLogin is the Messenger account, or nil before one is logged in. There is only ever one.
func (s *Service) currentLogin(ctx context.Context) *bridgev2.UserLogin {
	user, err := s.user(ctx)
	if err != nil {
		s.log.Err(err).Msg("Failed to get owner user")
		return nil
	}
	return user.GetDefaultLogin()
}

func (s *Service) recordSelf(ctx context.Context, login *bridgev2.UserLogin) error {
	_, err := s.store.Tx(ctx, func(tx *store.Tx) error {
		if err := tx.SetSelf(string(login.ID)); err != nil {
			return err
		}
		if login.RemoteName != "" {
			return tx.SetPersonName(string(login.ID), login.RemoteName)
		}
		return nil
	})
	return err
}

// Account is the logged-in Messenger account and its connection state.
type Account struct {
	LoggedIn bool   `json:"logged_in"`
	FBID     string `json:"fbid,omitempty"`
	Name     string `json:"name,omitempty"`
	// From the bridge: CONNECTED, CONNECTING, TRANSIENT_DISCONNECT, BAD_CREDENTIALS, UNKNOWN_ERROR, LOGGED_OUT, ...
	State        string `json:"state"`
	StateError   string `json:"state_error,omitempty"`
	StateMessage string `json:"state_message,omitempty"`
}

func (s *Service) Account(ctx context.Context) Account {
	login := s.currentLogin(ctx)
	if login == nil {
		return Account{State: "LOGGED_OUT"}
	}
	st := s.mx.BridgeStatus()
	return Account{
		LoggedIn:     true,
		FBID:         string(login.ID),
		Name:         login.RemoteName,
		State:        string(st.StateEvent),
		StateError:   string(st.Error),
		StateMessage: st.Message,
	}
}

func (s *Service) Logout(ctx context.Context) error {
	login := s.currentLogin(ctx)
	if login == nil {
		return nil
	}
	login.Logout(ctx)
	return nil
}

// Reconnect drops and re-establishes the connection to Meta, eg after an unknown error.
func (s *Service) Reconnect(ctx context.Context) error {
	login := s.currentLogin(ctx)
	if login == nil {
		return fmt.Errorf("not logged in")
	}
	login.Client.(*connector.MetaClient).FullReconnect()
	return nil
}
