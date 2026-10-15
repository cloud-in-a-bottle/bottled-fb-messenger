package messenger

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/connector"
	"go.mau.fi/util/configupgrade"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/events"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/files"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/localmx"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/store"
)

// fakeNetwork stands in for the Messenger connector: the tests feed remote events to the real bridgev2 portal
// logic, which talks to the real local connector and store.
type fakeNetwork struct {
	mu       sync.Mutex
	sent     []*bridgev2.MatrixMessage
	failSend bool
	history  map[networkid.PortalID][]*bridgev2.BackfillMessage
}

func (n *fakeNetwork) Init(*bridgev2.Bridge)            {}
func (n *fakeNetwork) Start(context.Context) error      { return nil }
func (n *fakeNetwork) GetBridgeInfoVersion() (int, int) { return 1, 1 }
func (n *fakeNetwork) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{DisplayName: "Fake", NetworkID: "fake", BeeperBridgeType: "fake"}
}
func (n *fakeNetwork) GetDBMetaTypes() database.MetaTypes { return database.MetaTypes{} }
func (n *fakeNetwork) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{}
}
func (n *fakeNetwork) GetConfig() (string, any, configupgrade.Upgrader) { return "", nil, nil }
func (n *fakeNetwork) GetLoginFlows() []bridgev2.LoginFlow              { return nil }
func (n *fakeNetwork) CreateLogin(context.Context, *bridgev2.User, string) (bridgev2.LoginProcess, error) {
	return nil, fmt.Errorf("not supported")
}
func (n *fakeNetwork) LoadUserLogin(_ context.Context, login *bridgev2.UserLogin) error {
	login.Client = &fakeClient{n: n}
	return nil
}

type fakeClient struct {
	n *fakeNetwork
}

var (
	_ bridgev2.BackfillingNetworkAPI       = (*fakeClient)(nil)
	_ bridgev2.RedactionHandlingNetworkAPI = (*fakeClient)(nil)
)

func (c *fakeClient) Connect(context.Context)      {}
func (c *fakeClient) Disconnect()                  {}
func (c *fakeClient) IsLoggedIn() bool             { return true }
func (c *fakeClient) LogoutRemote(context.Context) {}
func (c *fakeClient) IsThisUser(_ context.Context, userID networkid.UserID) bool {
	return userID == "me"
}

func members(ids ...networkid.UserID) *bridgev2.ChatMemberList {
	list := &bridgev2.ChatMemberList{IsFull: true, MemberMap: bridgev2.ChatMemberMap{}}
	for _, userID := range ids {
		list.MemberMap.Set(bridgev2.ChatMember{EventSender: bridgev2.EventSender{Sender: userID, IsFromMe: userID == "me"}})
	}
	return list
}

func (c *fakeClient) GetChatInfo(_ context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	if portal.ID == "group" {
		name := "Weekend plans"
		return &bridgev2.ChatInfo{
			Name: &name, Type: new(database.RoomTypeDefault), Members: members("me", "alice", "bob"), CanBackfill: true,
		}, nil
	}
	info := &bridgev2.ChatInfo{Type: new(database.RoomTypeDM), Members: members("me", "alice"), CanBackfill: true}
	info.Members.OtherUserID = "alice"
	return info, nil
}

func (c *fakeClient) GetUserInfo(_ context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	names := map[networkid.UserID]string{"me": "Me Myself", "alice": "Alice", "bob": "Bob"}
	name := names[ghost.ID]
	return &bridgev2.UserInfo{Name: &name}, nil
}

func (c *fakeClient) GetCapabilities(context.Context, *bridgev2.Portal) *event.RoomFeatures {
	return &event.RoomFeatures{Reply: event.CapLevelFullySupported, Edit: event.CapLevelFullySupported, Delete: event.CapLevelFullySupported}
}

func (c *fakeClient) HandleMatrixMessage(_ context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	c.n.mu.Lock()
	defer c.n.mu.Unlock()
	if c.n.failSend {
		return nil, fmt.Errorf("meta said no")
	}
	c.n.sent = append(c.n.sent, msg)
	return &bridgev2.MatrixMessageResponse{DB: &database.Message{
		ID: networkid.MessageID(fmt.Sprintf("sent-%d", len(c.n.sent))), SenderID: "me", Timestamp: time.Now(),
	}}, nil
}

func (c *fakeClient) HandleMatrixMessageRemove(context.Context, *bridgev2.MatrixMessageRemove) error {
	return nil
}

func (c *fakeClient) FetchMessages(_ context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	c.n.mu.Lock()
	defer c.n.mu.Unlock()
	if !params.Forward {
		return &bridgev2.FetchMessagesResponse{}, nil
	}
	return &bridgev2.FetchMessagesResponse{Messages: c.n.history[params.Portal.ID], Forward: true}, nil
}

type harness struct {
	t      *testing.T
	ctx    context.Context
	net    *fakeNetwork
	br     *bridgev2.Bridge
	store  *store.Store
	login  *bridgev2.UserLogin
	broker *events.Broker
	svc    *Service
}

func newHarness(t *testing.T) *harness {
	return newHarnessIn(t, t.TempDir())
}

// newHarnessIn lays out dir like the app's data: sqlite/{main,bridge}.db and data/attachments.
func newHarnessIn(t *testing.T, dir string) *harness {
	log := zerolog.New(zerolog.NewTestWriter(t)).Level(zerolog.InfoLevel)
	if err := os.MkdirAll(filepath.Join(dir, "sqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "sqlite", "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs, err := files.New(filepath.Join(dir, "data", "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := dbutil.NewFromConfig(dbOwner, dbutil.Config{PoolConfig: dbutil.PoolConfig{
		Type: "sqlite3-fk-wal", URI: fmt.Sprintf("file:%s?_txlock=immediate", filepath.Join(dir, "sqlite", "bridge.db")), MaxOpenConns: 5,
	}}, dbutil.ZeroLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	net := &fakeNetwork{history: map[networkid.PortalID][]*bridgev2.BackfillMessage{}}
	mx := localmx.New(st, fs, broker, log)
	br := bridgev2.NewBridge("", db, log, bridgeConfig(), mx, net, commands.NewProcessor)
	ctx := log.WithContext(context.Background())
	if err = br.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(br.Stop)
	user, err := br.GetUserByMXID(ctx, localmx.OwnerMXID)
	if err != nil {
		t.Fatal(err)
	}
	login, err := user.NewLogin(ctx, &database.UserLogin{ID: "me", RemoteName: "Me Myself"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{br: br, meta: &connector.MetaConnector{}, mx: mx, store: st, files: fs, broker: broker, log: log}
	h := &harness{t: t, ctx: ctx, net: net, br: br, store: st, login: login, broker: broker, svc: svc}
	if err = svc.recordSelf(ctx, login); err != nil {
		t.Fatal(err)
	}
	return h
}

func dmKey() networkid.PortalKey    { return networkid.PortalKey{ID: "alice", Receiver: "me"} }
func groupKey() networkid.PortalKey { return networkid.PortalKey{ID: "group", Receiver: "me"} }

func textMessage(key networkid.PortalKey, sender networkid.UserID, msgID networkid.MessageID, body string, ts time.Time) *simplevent.Message[string] {
	return &simplevent.Message[string]{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventMessage,
			PortalKey:    key,
			Sender:       bridgev2.EventSender{Sender: sender, IsFromMe: sender == "me"},
			CreatePortal: true,
			Timestamp:    ts,
		},
		ID:   msgID,
		Data: body,
		ConvertMessageFunc: func(_ context.Context, _ *bridgev2.Portal, _ bridgev2.MatrixAPI, data string) (*bridgev2.ConvertedMessage, error) {
			return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
				Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: data},
			}}}, nil
		},
	}
}

func (h *harness) queue(evt bridgev2.RemoteEvent) {
	h.t.Helper()
	res := h.login.QueueRemoteEvent(evt)
	if !res.Success {
		h.t.Fatalf("remote event not handled: %+v", res)
	}
}

func (h *harness) conversationID(key networkid.PortalKey) int64 {
	h.t.Helper()
	id, err := h.store.ConversationByRoom(h.ctx, string(localmx.RoomIDFor(key)))
	if err != nil {
		h.t.Fatalf("conversation for %v: %v", key, err)
	}
	return id
}

func (h *harness) messages(key networkid.PortalKey) []store.Message {
	h.t.Helper()
	page, err := h.store.MessagesPage(h.ctx, h.conversationID(key), 0, 100)
	if err != nil {
		h.t.Fatal(err)
	}
	return page.Messages
}

func TestIncomingMessageCreatesConversation(t *testing.T) {
	h := newHarness(t)
	h.queue(textMessage(dmKey(), "alice", "m1", "hello there", time.UnixMilli(1_700_000_000_000)))

	list, err := h.store.ListConversations(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Kind != "dm" || list[0].Name != "Alice" || list[0].Preview != "hello there" || list[0].UnreadCount != 1 {
		t.Fatalf("unexpected conversation list: %+v", list)
	}
	msgs := h.messages(dmKey())
	if len(msgs) != 1 || msgs[0].Body != "hello there" || msgs[0].AuthorName != "Alice" || msgs[0].Outgoing || msgs[0].SentAt != 1_700_000_000_000 {
		t.Fatalf("unexpected messages: %+v", msgs)
	}

	// The same message again (eg redelivered after a reconnect) isn't duplicated.
	h.queue(textMessage(dmKey(), "alice", "m1", "hello there", time.UnixMilli(1_700_000_000_000)))
	if msgs = h.messages(dmKey()); len(msgs) != 1 {
		t.Fatalf("message duplicated: %+v", msgs)
	}
}

func TestOwnMessageFromOtherDeviceIsOutgoing(t *testing.T) {
	h := newHarness(t)
	h.queue(textMessage(dmKey(), "alice", "m1", "hi", time.UnixMilli(1_700_000_000_000)))
	h.queue(textMessage(dmKey(), "me", "m2", "hi back", time.UnixMilli(1_700_000_001_000)))
	msgs := h.messages(dmKey())
	if len(msgs) != 2 || !msgs[1].Outgoing || msgs[1].AuthorName != "Me Myself" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
}

func TestReactionEditReceiptAndDelete(t *testing.T) {
	h := newHarness(t)
	h.queue(textMessage(dmKey(), "me", "m1", "original", time.UnixMilli(1_700_000_000_000)))

	h.queue(&simplevent.Reaction{
		EventMeta:     simplevent.EventMeta{Type: bridgev2.RemoteEventReaction, PortalKey: dmKey(), Sender: bridgev2.EventSender{Sender: "alice"}},
		TargetMessage: "m1",
		Emoji:         "👍",
	})
	edit := textMessage(dmKey(), "me", "", "", time.UnixMilli(1_700_000_005_000))
	edit.Type = bridgev2.RemoteEventEdit
	edit.TargetMessage = "m1"
	edit.ConvertEditFunc = func(_ context.Context, _ *bridgev2.Portal, _ bridgev2.MatrixAPI, existing []*database.Message, _ string) (*bridgev2.ConvertedEdit, error) {
		return &bridgev2.ConvertedEdit{ModifiedParts: []*bridgev2.ConvertedEditPart{{
			Part: existing[0], Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "edited"},
		}}}, nil
	}
	h.queue(edit)
	h.queue(&simplevent.Receipt{
		EventMeta:  simplevent.EventMeta{Type: bridgev2.RemoteEventReadReceipt, PortalKey: dmKey(), Sender: bridgev2.EventSender{Sender: "alice"}},
		LastTarget: "m1",
	})

	msgs := h.messages(dmKey())
	if len(msgs) != 1 {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
	m := msgs[0]
	if m.Body != "edited" || m.EditedAt != 1_700_000_005_000 {
		t.Fatalf("edit not applied: %+v", m)
	}
	if len(m.Reactions) != 1 || m.Reactions[0].Emoji != "👍" || m.Reactions[0].ReactorName != "Alice" {
		t.Fatalf("reaction not applied: %+v", m.Reactions)
	}
	if m.Status != "" {
		t.Fatalf("message from another device shouldn't have a send status: %q", m.Status)
	}

	h.queue(&simplevent.MessageRemove{
		EventMeta:     simplevent.EventMeta{Type: bridgev2.RemoteEventMessageRemove, PortalKey: dmKey(), Sender: bridgev2.EventSender{Sender: "me", IsFromMe: true}},
		TargetMessage: "m1",
	})
	m = h.messages(dmKey())[0]
	if !m.Deleted || m.Body != "" || len(m.Reactions) != 0 {
		t.Fatalf("delete not applied: %+v", m)
	}
}

func TestGroupMembershipAndBackfill(t *testing.T) {
	h := newHarness(t)
	h.net.history["group"] = []*bridgev2.BackfillMessage{
		{
			ConvertedMessage: &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
				Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "old one"},
			}}},
			Sender: bridgev2.EventSender{Sender: "bob"}, ID: "old1", Timestamp: time.UnixMilli(1_600_000_000_000),
			Reactions: []*bridgev2.BackfillReaction{{Sender: bridgev2.EventSender{Sender: "alice"}, Emoji: "😂"}},
		},
		{
			ConvertedMessage: &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
				Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "old two"},
			}}},
			Sender: bridgev2.EventSender{Sender: "me", IsFromMe: true}, ID: "old2", Timestamp: time.UnixMilli(1_600_000_001_000),
		},
	}
	h.queue(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventChatResync, PortalKey: groupKey(), CreatePortal: true},
	})

	detail, err := h.store.ConversationDetail(h.ctx, h.conversationID(groupKey()))
	if err != nil {
		t.Fatal(err)
	}
	if detail.Summary.Name != "Weekend plans" || detail.Summary.Kind != "group" || len(detail.Members) != 3 {
		t.Fatalf("unexpected group: %+v", detail)
	}
	msgs := h.messages(groupKey())
	if len(msgs) != 2 || msgs[0].Body != "old one" || msgs[1].Body != "old two" || !msgs[1].Outgoing {
		t.Fatalf("backfill not stored: %+v", msgs)
	}
	if len(msgs[0].Reactions) != 1 || msgs[0].Reactions[0].Emoji != "😂" {
		t.Fatalf("backfilled reaction not stored: %+v", msgs[0].Reactions)
	}

	// Bob leaving shows up in the timeline.
	h.queue(&simplevent.ChatInfoChange{
		EventMeta: simplevent.EventMeta{
			Type: bridgev2.RemoteEventChatInfoChange, PortalKey: groupKey(),
			Sender: bridgev2.EventSender{Sender: "bob"}, Timestamp: time.UnixMilli(1_700_000_000_000),
		},
		ChatInfoChange: &bridgev2.ChatInfoChange{MemberChanges: &bridgev2.ChatMemberList{MemberMap: bridgev2.ChatMemberMap{
			"bob": {EventSender: bridgev2.EventSender{Sender: "bob"}, Membership: event.MembershipLeave},
		}}},
	})
	msgs = h.messages(groupKey())
	last := msgs[len(msgs)-1]
	if last.Kind != "update" || last.AuthorName != "Bob" || last.Body != "left the group" {
		t.Fatalf("leave not in timeline: %+v", last)
	}
}

func TestSendFromHereGetsStatus(t *testing.T) {
	h := newHarness(t)
	h.queue(textMessage(dmKey(), "alice", "m1", "hi", time.UnixMilli(1_700_000_000_000)))
	conversationID := h.conversationID(dmKey())

	svc := &Service{br: h.br, store: h.store, broker: h.broker, log: zerolog.Nop()}
	svc.meta = nil
	evt := &event.Event{
		ID:        "$local-1",
		Type:      event.EventMessage,
		Sender:    localmx.OwnerMXID,
		RoomID:    localmx.RoomIDFor(dmKey()),
		Timestamp: time.Now().UnixMilli(),
		Content:   event.Content{Parsed: &event.MessageEventContent{MsgType: event.MsgText, Body: "sent from here"}},
	}
	_, err := h.store.Tx(h.ctx, func(tx *store.Tx) error {
		self, err := tx.SelfPerson()
		if err != nil {
			return err
		}
		_, err = tx.PutPart(store.NewPart{
			ConversationID: conversationID, AuthorID: self, EventID: string(evt.ID), SentAt: evt.Timestamp,
			Kind: "message", Body: "sent from here", Status: "pending", Source: store.SourceSent,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.queue(evt); err != nil {
		t.Fatal(err)
	}
	if len(h.net.sent) != 1 || h.net.sent[0].Content.Body != "sent from here" {
		t.Fatalf("message not handed to the network: %+v", h.net.sent)
	}
	msgs := h.messages(dmKey())
	last := msgs[len(msgs)-1]
	if last.Status != "sent" || !last.Outgoing {
		t.Fatalf("unexpected status: %+v", last)
	}

	// Alice reading it marks it read.
	h.queue(&simplevent.Receipt{
		EventMeta:  simplevent.EventMeta{Type: bridgev2.RemoteEventReadReceipt, PortalKey: dmKey(), Sender: bridgev2.EventSender{Sender: "alice"}},
		LastTarget: "sent-1",
	})
	msgs = h.messages(dmKey())
	if last = msgs[len(msgs)-1]; last.Status != "read" {
		t.Fatalf("expected read status, got %+v", last)
	}
}

// waitFor polls the newest message in a conversation until check accepts it.
func (h *harness) waitFor(key networkid.PortalKey, check func(m store.Message) bool) store.Message {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		msgs := h.messages(key)
		if len(msgs) > 0 && check(msgs[len(msgs)-1]) {
			return msgs[len(msgs)-1]
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out; messages: %+v", msgs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFailedSendRetryAndDiscard(t *testing.T) {
	h := newHarness(t)
	h.queue(textMessage(dmKey(), "alice", "m1", "hi", time.UnixMilli(1_700_000_000_000)))
	conversationID := h.conversationID(dmKey())

	h.net.mu.Lock()
	h.net.failSend = true
	h.net.mu.Unlock()
	failedID, err := h.svc.Send(h.ctx, conversationID, "first try", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := h.waitFor(dmKey(), func(m store.Message) bool { return m.Status == "failed" })
	if failed.ID != failedID || failed.Body != "first try" || failed.Error == "" {
		t.Fatalf("unexpected failed message: %+v", failed)
	}

	h.net.mu.Lock()
	h.net.failSend = false
	h.net.mu.Unlock()
	if _, err = h.svc.Retry(h.ctx, failedID); err != nil {
		t.Fatal(err)
	}
	sent := h.waitFor(dmKey(), func(m store.Message) bool { return m.Status == "sent" })
	if sent.Body != "first try" || sent.ID == failedID {
		t.Fatalf("unexpected retried message: %+v", sent)
	}
	for _, m := range h.messages(dmKey()) {
		if m.ID == failedID {
			t.Fatalf("failed copy wasn't removed")
		}
	}
	if err = h.svc.Discard(h.ctx, sent.ID); err == nil {
		t.Fatalf("discarding a sent message should fail")
	}
}
