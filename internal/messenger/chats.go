package messenger

import (
	"context"
	"errors"
	"fmt"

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
}

// SearchPeople searches Messenger for people you can message, the way the messenger.com search box does.
func (s *Service) SearchPeople(ctx context.Context, query string) ([]FoundPerson, error) {
	login := s.currentLogin(ctx)
	if login == nil {
		return nil, ErrNotLoggedIn
	}
	api, ok := login.Client.(bridgev2.UserSearchingNetworkAPI)
	if !ok {
		return nil, errors.New("the connector can't search for people")
	}
	results, err := api.SearchUsers(ctx, query)
	if err != nil {
		return nil, err
	}
	found := []FoundPerson{}
	for _, r := range results {
		var name string
		if r.UserInfo != nil && r.UserInfo.Name != nil {
			name = *r.UserInfo.Name
		} else if r.Ghost != nil {
			name = r.Ghost.Name
		}
		found = append(found, FoundPerson{FBID: string(r.UserID), Name: name})
	}
	return found, nil
}
