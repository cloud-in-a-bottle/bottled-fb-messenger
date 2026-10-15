package messenger

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/connector"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/bridge"
)

// SearchPeople searches Messenger for people you can message, sending the same requests as the messenger.com search
// box. (The connector's own search drops whether a result is a contact, which is what tells same-name people apart.)
func SearchPeople(ctx context.Context, login *bridgev2.UserLogin, query string) ([]bridge.FoundPerson, error) {
	client := login.Client.(*connector.MetaClient).Client
	if client == nil {
		return nil, bridge.ErrNotLoggedIn
	}
	task := &socket.SearchUserTask{
		Query: query,
		SupportedTypes: []table.SearchType{
			table.SearchTypeContact, table.SearchTypeGroup, table.SearchTypePage, table.SearchTypeNonContact,
			table.SearchTypeIGContactFollowing, table.SearchTypeIGContactNonFollowing,
			table.SearchTypeIGNonContactFollowing, table.SearchTypeIGNonContactNonFollowing,
			table.SearchTypeCommunityMessagingThread,
		},
		SurfaceType: 5,
	}
	secondary := *task
	secondary.Secondary = true
	go func() {
		// The web client sends this alongside; its response has nothing we need.
		if _, err := client.ExecuteTasks(context.WithoutCancel(ctx), &secondary); err != nil {
			zerolog.Ctx(ctx).Debug().Err(err).Msg("Secondary search request failed")
		}
	}()
	resp, err := client.ExecuteTasks(ctx, task)
	if err != nil {
		return nil, fmt.Errorf("searching Messenger: %w", err)
	}
	// People you already chat with come back as their chat (OtherUserId set), which Messenger doesn't mark as
	// messageable since it's a chat rather than a person; everyone else comes back as a person.
	found := []bridge.FoundPerson{}
	seen := make(map[int64]int)
	for _, r := range resp.LSInsertSearchResult {
		fbid := r.GetFBID()
		hasChat := r.OtherUserId != 0
		if !r.ThreadType.IsOneToOne() || fbid == 0 || (!r.CanViewerMessage && !hasChat) {
			continue
		}
		line := r.ContextLine
		if r.SecondaryContextLine != "" {
			line = strings.TrimSpace(line + " · " + r.SecondaryContextLine)
		}
		p := bridge.FoundPerson{
			RemoteID:  strconv.FormatInt(fbid, 10),
			Name:      r.DisplayName,
			HasChat:   hasChat,
			IsContact: hasChat || (r.Type_ == table.SearchTypeContact && !r.IsViewerUnconnected),
			Context:   strings.Trim(line, " ·"),
		}
		if i, ok := seen[fbid]; ok {
			found[i].HasChat = found[i].HasChat || p.HasChat
			found[i].IsContact = found[i].IsContact || p.IsContact
			continue
		}
		seen[fbid] = len(found)
		found = append(found, p)
	}
	// Chats first, then contacts, then everyone else, as Messenger itself orders them.
	sort.SliceStable(found, func(i, j int) bool {
		rank := func(p bridge.FoundPerson) int {
			switch {
			case p.HasChat:
				return 0
			case p.IsContact:
				return 1
			}
			return 2
		}
		return rank(found[i]) < rank(found[j])
	})
	return found, nil
}
