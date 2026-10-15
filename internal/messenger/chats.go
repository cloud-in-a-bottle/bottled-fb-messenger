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
