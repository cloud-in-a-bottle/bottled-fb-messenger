package messenger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.mau.fi/mautrix-meta/pkg/connector"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"

	"maunium.net/go/mautrix/bridgev2"
)

var ErrNotLoggedIn = errors.New("not logged in to Messenger")

// StartChat opens (creating if needed) the one-to-one chat with a Meta user, and returns its conversation ID.
func (s *Service) StartChat(ctx context.Context, fbid string) (int64, error) {
	login := s.currentLogin(ctx)
	if login == nil {
		return 0, ErrNotLoggedIn
	}
	api, ok := login.Client.(bridgev2.IdentifierResolvingNetworkAPI)
	if !ok {
		return 0, errors.New("the connector can't start chats")
	}
	resp, err := api.ResolveIdentifier(ctx, fbid, true)
	if err != nil {
		return 0, err
	} else if resp == nil || resp.Chat == nil {
		return 0, fmt.Errorf("couldn't find a chat with %s", fbid)
	}
	portal := resp.Chat.Portal
	if portal == nil {
		if portal, err = s.br.GetPortalByKey(ctx, resp.Chat.PortalKey); err != nil {
			return 0, err
		}
	}
	if err = portal.CreateMatrixRoom(ctx, login, resp.Chat.PortalInfo); err != nil {
		return 0, err
	}
	return s.store.ConversationByRoom(ctx, string(portal.MXID))
}

// FoundPerson is a Messenger user found by searching.
type FoundPerson struct {
	FBID string `json:"fbid"`
	Name string `json:"name"`
	// You already have a one-to-one chat with them on Messenger.
	HasChat bool `json:"has_chat"`
	// Messenger counts them as connected to you, not just anyone on Facebook.
	IsContact bool `json:"is_contact"`
	// What Messenger shows under the name, eg "Friends on Facebook" or "Lives in Boston".
	Context string `json:"context,omitempty"`
}

// SearchPeople searches Messenger for people you can message, sending the same requests as the messenger.com search
// box. (The connector's own search drops whether a result is a contact, which is what tells same-name people apart.)
func (s *Service) SearchPeople(ctx context.Context, query string) ([]FoundPerson, error) {
	login := s.currentLogin(ctx)
	if login == nil {
		return nil, ErrNotLoggedIn
	}
	client := login.Client.(*connector.MetaClient).Client
	if client == nil {
		return nil, ErrNotLoggedIn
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
			s.log.Debug().Err(err).Msg("Secondary search request failed")
		}
	}()
	resp, err := client.ExecuteTasks(ctx, task)
	if err != nil {
		return nil, fmt.Errorf("searching Messenger: %w", err)
	}
	// People you already chat with come back as their chat (OtherUserId set), which Messenger doesn't mark as
	// messageable since it's a chat rather than a person; everyone else comes back as a person.
	found := []FoundPerson{}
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
		p := FoundPerson{
			FBID:      strconv.FormatInt(fbid, 10),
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
		rank := func(p FoundPerson) int {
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
