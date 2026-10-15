package messenger

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/localmx"
)

// imageMessage converts to a photo with a caption, uploaded through the intent like the real connector does.
func imageMessage(sender string, msgID string, png []byte, caption string, ts time.Time) *simplevent.Message[string] {
	msg := textMessage(dmKey(), "alice", "", "", ts)
	msg.Sender = bridgev2.EventSender{Sender: "alice"}
	if sender == "me" {
		msg.Sender = bridgev2.EventSender{Sender: "me", IsFromMe: true}
	}
	msg.ID = networkid.MessageID("img-" + msgID)
	msg.ConvertMessageFunc = func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, _ string) (*bridgev2.ConvertedMessage, error) {
		uri, _, err := intent.UploadMedia(ctx, portal.MXID, png, "photo.png", "image/png")
		if err != nil {
			return nil, err
		}
		body := "photo.png"
		if caption != "" {
			body = caption
		}
		return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgImage, Body: body, FileName: "photo.png", URL: uri,
				Info: &event.FileInfo{MimeType: "image/png", Size: len(png), Width: 180, Height: 180},
			},
		}}}, nil
	}
	return msg
}

func TestImageMessage(t *testing.T) {
	h := newHarness(t)
	png := []byte("\x89PNG\r\n\x1a\nnot really a png")
	h.queue(imageMessage("alice", "1", png, "look at this", time.UnixMilli(1_700_000_000_000)))
	msgs := h.messages(dmKey())
	if len(msgs) != 1 || len(msgs[0].Attachments) != 1 {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
	a := msgs[0].Attachments[0]
	if a.Status != "present" || a.Caption != "look at this" || a.Filename != "photo.png" || a.ContentType != "image/png" {
		t.Fatalf("unexpected attachment: %+v", a)
	}
	f, err := h.store.AttachmentFile(h.ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.SHA256 == "" || localmx.SHAFromContentURI(localmx.ContentURI(f.SHA256)) != f.SHA256 {
		t.Fatalf("unexpected file: %+v", f)
	}
}

// TestSeedDevData fills a data directory with sample chats for looking at the UI, when DEV_SEED_DIR is set:
//
//	DEV_SEED_DIR=/tmp/seed go test -tags sqlite_fts5 -run TestSeedDevData ./internal/messenger/
func TestSeedDevData(t *testing.T) {
	dir := os.Getenv("DEV_SEED_DIR")
	if dir == "" {
		t.Skip("DEV_SEED_DIR not set")
	}
	h := newHarnessIn(t, dir)
	png, err := os.ReadFile(filepath.Join("..", "web", "static", "apple-touch-icon.png"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-26 * time.Hour)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	h.queue(textMessage(dmKey(), "alice", "a1", "Hey! Are we still on for Saturday?", at(0)))
	h.queue(textMessage(dmKey(), "me", "a2", "Yes! Looking forward to it", at(3)))
	h.queue(imageMessage("alice", "a3", png, "Found this bottle at the market 😄", at(5)))
	h.queue(&simplevent.Reaction{
		EventMeta:     simplevent.EventMeta{Type: bridgev2.RemoteEventReaction, PortalKey: dmKey(), Sender: bridgev2.EventSender{Sender: "me", IsFromMe: true}},
		TargetMessage: "img-a3",
		Emoji:         "😆",
	})
	h.queue(textMessage(dmKey(), "alice", "a4", "Also https://example.com has the details", at(24*60+30)))
	h.net.history["group"] = []*bridgev2.BackfillMessage{{
		ConvertedMessage: &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "Who's bringing snacks?"},
		}}},
		Sender: bridgev2.EventSender{Sender: "bob"}, ID: "g1", Timestamp: at(60),
	}}
	h.queue(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventChatResync, PortalKey: groupKey(), CreatePortal: true},
	})
	h.queue(textMessage(groupKey(), "alice", "g2", "I can bring chips", at(62)))
}
