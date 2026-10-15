// Package messenger is what's specific to Messenger: mautrix-meta's connector and its settings, the people search,
// and the UI's branding.
package messenger

import (
	"fmt"
	"time"

	"go.mau.fi/mautrix-meta/pkg/connector"
	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/bridge"
)

const (
	threadListPages     = 3
	threadListPageDelay = 15 * time.Second
)

// DBOwner marks the bridge database as this app's, so it isn't mistaken for another program's.
const DBOwner = "bottled-fb-messenger"

// Messenger's own limit for attachments is 25MB; this only bounds what the bridge will download.
const maxFileSize = 512 * 1024 * 1024

// Options sets up the bridge with mautrix-meta's Messenger connector.
func Options() (bridge.Options, error) {
	meta := &connector.MetaConnector{}
	if err := yaml.Unmarshal([]byte(connector.ExampleConfig), &meta.Config); err != nil {
		return bridge.Options{}, fmt.Errorf("failed to load connector defaults: %w", err)
	}
	// The connector pages through the whole inbox on first connect, one page every 2s by default. A few pages,
	// slowly, is closer to someone scrolling their chat list; older chats appear when there's activity in them, or
	// can be opened with New chat.
	meta.Config.ThreadBackfill.BatchCount = threadListPages
	meta.Config.ThreadBackfill.BatchDelay = threadListPageDelay
	return bridge.Options{
		Connector:    meta,
		DBOwner:      DBOwner,
		MaxFileSize:  maxFileSize,
		SearchPeople: SearchPeople,
		Reconnect: func(login *bridgev2.UserLogin) {
			login.Client.(*connector.MetaClient).FullReconnect()
		},
	}, nil
}
