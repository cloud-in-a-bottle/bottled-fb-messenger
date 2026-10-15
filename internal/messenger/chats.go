package messenger

import (
	"context"
	"errors"
	"fmt"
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
	// Messenger counts them as a contact (a friend, or someone you've chatted with), not just anyone on Facebook.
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
	found := []FoundPerson{}
	for _, r := range resp.LSInsertSearchResult {
		if !r.ThreadType.IsOneToOne() || !r.CanViewerMessage || r.GetFBID() == 0 {
			continue
		}
		line := r.ContextLine
		if r.SecondaryContextLine != "" {
			line = strings.TrimSpace(line + " · " + r.SecondaryContextLine)
		}
		found = append(found, FoundPerson{
			FBID:      strconv.FormatInt(r.GetFBID(), 10),
			Name:      r.DisplayName,
			IsContact: r.Type_ == table.SearchTypeContact && !r.IsViewerUnconnected,
			Context:   strings.Trim(line, " ·"),
		})
	}
	return found, nil
}

// SearchDebug is TEMPORARY: the raw search results of both requests, unfiltered.
func (s *Service) SearchDebug(ctx context.Context, query string) (map[string]any, error) {
	login := s.currentLogin(ctx)
	if login == nil {
		return nil, ErrNotLoggedIn
	}
	client := login.Client.(*connector.MetaClient).Client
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
	primary, err := client.ExecuteTasks(ctx, task)
	if err != nil {
		return nil, err
	}
	second, err := client.ExecuteTasks(ctx, &secondary)
	if err != nil {
		return nil, err
	}
	return map[string]any{"primary": primary.LSInsertSearchResult, "secondary": second.LSInsertSearchResult}, nil
}
