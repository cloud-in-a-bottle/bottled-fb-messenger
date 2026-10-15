package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/events"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/files"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/store"
)

// A tiny valid GIF.
var gif = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

// writeExport builds a zip shaped like Messenger's secure storage export.
func writeExport(t *testing.T, path string, threads map[string]exportThread, media map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, th := range threads {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.NewEncoder(w).Encode(th); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range media {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// fakeChats stands in for Messenger's search and chat creation.
type fakeChats struct {
	st      *store.Store
	search  map[string][]PersonOption
	started []string
}

func (c *fakeChats) SearchPeople(_ context.Context, name string) ([]PersonOption, error) {
	return c.search[name], nil
}

// StartChat creates the DM the way the bridge would, as a live (not read-only) conversation.
func (c *fakeChats) StartChat(ctx context.Context, remoteID string) (int64, error) {
	c.started = append(c.started, remoteID)
	var id int64
	_, err := c.st.Tx(ctx, func(tx *store.Tx) error {
		person, err := tx.Person(remoteID)
		if err != nil {
			return err
		}
		if id, err = tx.UpsertConversation("!"+remoteID+".100:fb.local", remoteID, store.KindDM); err != nil {
			return err
		}
		if _, err = tx.SetMembership(id, person, "join"); err != nil {
			return err
		}
		return tx.SetConversationOtherPerson(id, person)
	})
	return id, err
}

type fixture struct {
	chats   *fakeChats
	t       *testing.T
	ctx     context.Context
	st      *store.Store
	fs      *files.Store
	mgr     *Manager
	dir     string
	aliceDM int64
}

// newFixture sets up a store like the bridge would leave it: the owner, and a DM with Alice holding one message
// that is also in the export.
func newFixture(t *testing.T) *fixture {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs, err := files.New(filepath.Join(dir, "files"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: context.Background(), st: st, fs: fs, dir: dir, chats: &fakeChats{st: st, search: map[string][]PersonOption{}}}
	_, err = st.Tx(f.ctx, func(tx *store.Tx) error {
		if err := tx.SetSelf("100"); err != nil {
			return err
		}
		if err := tx.SetPersonName("100", "Pat Owner"); err != nil {
			return err
		}
		if err := tx.SetPersonName("200", "Alice Example"); err != nil {
			return err
		}
		alice, err := tx.Person("200")
		if err != nil {
			return err
		}
		if f.aliceDM, err = tx.UpsertConversation("!200.100:fb.local", "200", store.KindDM); err != nil {
			return err
		}
		if _, err = tx.SetMembership(f.aliceDM, alice, "join"); err != nil {
			return err
		}
		if err = tx.SetConversationOtherPerson(f.aliceDM, alice); err != nil {
			return err
		}
		// Arrived live after login; the encrypted protocol's timestamps are in whole seconds.
		_, err = tx.PutPart(store.NewPart{
			ConversationID: f.aliceDM, AuthorID: alice, RemoteID: "wa-1", EventID: "$live", SentAt: 1_700_000_100_000,
			Kind: "message", Body: "already here", Source: store.SourceLive,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mgr, err = NewManager(filepath.Join(dir, "imports"), st, fs, events.NewBroker(), f.chats, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func sampleExport() (map[string]exportThread, map[string][]byte) {
	threads := map[string]exportThread{
		"Alice Example_0.json": {
			Participants: []string{"Alice Example", "Pat Owner"},
			ThreadName:   "Alice Example_0",
			Messages: []exportMessage{
				{SenderName: "Alice Example", Timestamp: 1_700_000_000_000, Type: "text", Text: "hi from before", Media: []exportMedia{}, Reactions: []exportReaction{{Actor: "Pat Owner", Reaction: "❤"}}},
				{SenderName: "Pat Owner", Timestamp: 1_700_000_001_000, Type: "media", Media: []exportMedia{{URI: "./media/abc.gif"}}, Reactions: []exportReaction{}},
				// A second photo sent at the same moment, which the export lists as its own message.
				{SenderName: "Pat Owner", Timestamp: 1_700_000_001_000, Type: "media", Media: []exportMedia{{URI: "./media/def.png"}}, Reactions: []exportReaction{}},
				{SenderName: "Pat Owner", Timestamp: 1_700_000_002_000, Type: "media", Media: []exportMedia{{URI: "Failed to download media"}}, Reactions: []exportReaction{}},
				{SenderName: "Alice Example", Timestamp: 1_700_000_003_000, Type: "placeholder", Text: "This message was unsent", IsUnsent: true, Media: []exportMedia{}, Reactions: []exportReaction{}},
				{SenderName: "Alice Example", Timestamp: 1_700_000_004_000, Type: "link", Text: "https://example.com", Media: []exportMedia{}, Reactions: []exportReaction{}},
				// The same message the bridge already stored, with the export's millisecond timestamp.
				{SenderName: "Alice Example", Timestamp: 1_700_000_100_420, Type: "text", Text: "already here", Media: []exportMedia{}, Reactions: []exportReaction{}},
			},
		},
		"Book club_1.json": {
			Participants: []string{"Pat Owner", "Bea", "Cal"},
			ThreadName:   "Book club_1",
			Messages: []exportMessage{
				{SenderName: "Bea", Timestamp: 1_700_000_005_000, Type: "text", Text: "chapter 3?", Media: []exportMedia{}, Reactions: []exportReaction{}},
				// Someone who has since left the group.
				{SenderName: "Dee", Timestamp: 1_700_000_006_000, Type: "text", Text: "bye all", Media: []exportMedia{}, Reactions: []exportReaction{}},
			},
		},
		"Nobody_2.json": {Participants: []string{"Pat Owner", "Nobody"}, ThreadName: "Nobody_2", Messages: []exportMessage{}},
	}
	return threads, map[string][]byte{"media/abc.gif": gif, "media/def.png": []byte("\x89PNG\r\n\x1a\nsecond photo")}
}

func (f *fixture) upload(path string) Status {
	f.t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		f.t.Fatal(err)
	}
	if err = f.mgr.Start(info.Size()); err != nil {
		f.t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	// Two chunks, the first one sent twice as a client retrying after a lost response would.
	half := int64(len(data) / 2)
	for _, chunk := range []struct{ off, end int64 }{{0, half}, {0, half}, {half, int64(len(data))}} {
		err = f.mgr.Append(chunk.off, bytesReader(data[chunk.off:chunk.end]))
		if err != nil && !(chunk.off == 0 && err == ErrWrongOffset) {
			f.t.Fatal(err)
		}
	}
	status, err := f.mgr.Analyze(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return status
}

func (f *fixture) runAndWait(selections []Selection) Status {
	f.t.Helper()
	if err := f.mgr.Run(selections, false); err != nil {
		f.t.Fatal(err)
	}
	for {
		s := f.mgr.Status()
		if s.State == StateDone || s.State == StateFailed {
			return s
		}
	}
}

func TestImport(t *testing.T) {
	f := newFixture(t)
	threads, media := sampleExport()
	zipPath := filepath.Join(f.dir, "export.zip")
	writeExport(t, zipPath, threads, media)

	status := f.upload(zipPath)
	plan := status.Plan
	if plan.SelfName != "Pat Owner" || plan.EmptyThreads != 1 || len(plan.Threads) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	byFile := map[string]ThreadPlan{}
	for _, tp := range plan.Threads {
		byFile[tp.File] = tp
	}
	if dm := byFile["Alice Example_0.json"]; dm.MatchID != f.aliceDM || dm.Kind != "dm" || dm.Messages != 7 {
		t.Fatalf("DM not matched: %+v", dm)
	}
	if group := byFile["Book club_1.json"]; group.MatchID != 0 || group.Kind != "group" || group.Name != "Book club" {
		t.Fatalf("unexpected group plan: %+v", group)
	}

	status = f.runAndWait([]Selection{
		{File: "Alice Example_0.json", Action: ActionMatch, ConversationID: f.aliceDM},
		{File: "Book club_1.json", Action: ActionNew},
	})
	want := Counts{ThreadsDone: 2, ThreadsTotal: 2, Imported: 8, Duplicates: 1, Media: 2, MediaMissing: 1}
	if status.State != StateDone || status.Counts != want {
		t.Fatalf("unexpected result: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "imports", "export.zip")); !os.IsNotExist(err) {
		t.Fatalf("upload not cleaned up: %v", err)
	}

	page, err := f.st.MessagesPage(f.ctx, f.aliceDM, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	msgs := page.Messages
	if len(msgs) != 7 {
		t.Fatalf("expected 6 imported + 1 live message, got %+v", msgs)
	}
	if msgs[0].Body != "hi from before" || len(msgs[0].Reactions) != 1 || !msgs[0].Reactions[0].Mine {
		t.Fatalf("unexpected first message: %+v", msgs[0])
	}
	if a := msgs[1].Attachments; !msgs[1].Outgoing || len(a) != 1 || a[0].Status != "present" || a[0].ContentType != "image/gif" || a[0].Width != 1 {
		t.Fatalf("unexpected media message: %+v", msgs[1])
	}
	if a := msgs[2].Attachments; len(a) != 1 || a[0].ContentType != "image/png" {
		t.Fatalf("second photo sent at the same time missing: %+v", msgs[2])
	}
	if a := msgs[3].Attachments; len(a) != 1 || a[0].Status != "missing" {
		t.Fatalf("unexpected missing-media message: %+v", msgs[3])
	}
	if !msgs[4].Deleted || msgs[4].Body != "" {
		t.Fatalf("unsent message not a placeholder: %+v", msgs[4])
	}
	if msgs[6].Body != "already here" {
		t.Fatalf("live message missing: %+v", msgs[6])
	}
	list, err := f.st.ListConversations(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var group *store.ConversationSummary
	for i := range list {
		if list[i].Name == "Book club" {
			group = &list[i]
		}
		// Only the message that arrived live counts as unread, not the imported history.
		if want := map[bool]int64{true: 1, false: 0}[list[i].ID == f.aliceDM]; list[i].UnreadCount != want {
			t.Fatalf("unexpected unread count: %+v", list[i])
		}
	}
	if group == nil || !group.ReadOnly || group.Kind != "group" {
		t.Fatalf("imported group missing: %+v", list)
	}

	// Importing the same export again adds nothing.
	f.upload(zipPath)
	status = f.runAndWait([]Selection{
		{File: "Alice Example_0.json", Action: ActionMatch, ConversationID: f.aliceDM},
		{File: "Book club_1.json", Action: ActionNew},
	})
	if status.Counts.Imported != 0 || status.Counts.Duplicates != 9 {
		t.Fatalf("re-import wasn't a no-op: %+v", status.Counts)
	}
	page, _ = f.st.MessagesPage(f.ctx, f.aliceDM, nil, 100)
	if len(page.Messages) != 7 {
		t.Fatalf("re-import duplicated messages: %d", len(page.Messages))
	}
}

func TestImportRequiresLogin(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fs, _ := files.New(filepath.Join(dir, "files"))
	mgr, err := NewManager(filepath.Join(dir, "imports"), st, fs, events.NewBroker(), &fakeChats{st: st}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	threads, media := sampleExport()
	writeExport(t, filepath.Join(dir, "export.zip"), threads, media)
	data, _ := os.ReadFile(filepath.Join(dir, "export.zip"))
	if err = mgr.Start(int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if err = mgr.Append(0, bytesReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err = mgr.Analyze(context.Background()); err != ErrNotLoggedIn || !IsUserError(err) {
		t.Fatalf("expected ErrNotLoggedIn, got %v", err)
	}
}

func TestNotAnExport(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.dir, "other.zip")
	writeExport(t, path, nil, map[string][]byte{"photos/x.jpg": gif})
	data, _ := os.ReadFile(path)
	if err := f.mgr.Start(int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if err := f.mgr.Append(0, bytesReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.mgr.Analyze(f.ctx); err == nil || !IsUserError(err) {
		t.Fatalf("expected a user error, got %v", err)
	}
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func TestDMNameMismatch(t *testing.T) {
	f := newFixture(t)
	threads, media := sampleExport()
	// The export knows Alice by a different name than her Messenger profile.
	th := threads["Alice Example_0.json"]
	th.Participants = []string{"Ali Ex", "Pat Owner"}
	for i := range th.Messages {
		if th.Messages[i].SenderName == "Alice Example" {
			th.Messages[i].SenderName = "Ali Ex"
		}
	}
	threads["Alice Example_0.json"] = th
	zipPath := filepath.Join(f.dir, "export.zip")
	writeExport(t, zipPath, threads, media)
	f.upload(zipPath)
	status := f.runAndWait([]Selection{{File: "Alice Example_0.json", Action: ActionMatch, ConversationID: f.aliceDM}})
	if status.State != StateDone || status.Counts.Duplicates != 1 {
		t.Fatalf("unexpected result: %+v", status)
	}
	page, err := f.st.MessagesPage(f.ctx, f.aliceDM, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Messages {
		if !m.Outgoing && m.AuthorName != "Alice Example" {
			t.Fatalf("message attributed to %q instead of the DM's other person", m.AuthorName)
		}
	}
}

func TestUnrecognizedDataBlocksImport(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.dir, "export.zip")
	zf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, _ := zw.Create("Alice Example_0.json")
	// A new field at each level, a new message type, an empty message, and a stray file.
	_, _ = w.Write([]byte(`{"participants": ["Alice Example", "Pat Owner"], "threadName": "Alice Example_0", "isArchived": true,
		"messages": [
			{"senderName": "Alice Example", "timestamp": 1700000000000, "type": "text", "text": "hi", "isUnsent": false,
				"media": [], "reactions": [{"actor": "Pat Owner", "reaction": "👍", "timestampMs": 1}], "replyTo": "x"},
			{"senderName": "Alice Example", "timestamp": 1700000001000, "type": "poll", "text": "lunch?", "isUnsent": false,
				"media": [{"uri": "./media/a.jpeg", "caption": "c"}], "reactions": []},
			{"senderName": "Alice Example", "timestamp": 1700000002000, "type": "link", "text": "", "isUnsent": false,
				"media": [], "reactions": []}
		]}`))
	for _, name := range []string{"media/a.jpeg", "media/orphan.jpeg", "stickers/s.png"} {
		w, _ = zw.Create(name)
		_, _ = w.Write(gif)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()

	status := f.upload(path)
	got := map[string]int{}
	for _, u := range status.Plan.Unrecognized {
		got[u.What] = u.Count
		if u.What != "file no message refers to, in media/" && u.What != "file no message refers to, in stickers/" &&
			(len(u.Chats) != 1 || u.Chats[0] != "Alice Example") {
			t.Errorf("%q: unexpected chats %v", u.What, u.Chats)
		}
	}
	want := map[string]int{
		`chat field "isArchived"`:                 1,
		`message field "replyTo"`:                 1,
		`reactions entry field "timestampMs"`:     1,
		`media entry field "caption"`:             1,
		`message type "poll"`:                     1,
		`"link" message with no text or media`:    1,
		"file no message refers to, in media/":    1,
		"file no message refers to, in stickers/": 1,
	}
	if len(got) != len(want) {
		t.Fatalf("unexpected findings: %v", got)
	}
	for what, n := range want {
		if got[what] != n {
			t.Errorf("%s: got %d, want %d (all: %v)", what, got[what], n, got)
		}
	}

	selections := []Selection{{File: "Alice Example_0.json", Action: ActionMatch, ConversationID: f.aliceDM}}
	if err = f.mgr.Run(selections, false); err != ErrUnrecognized || !IsUserError(err) {
		t.Fatalf("expected the import to refuse, got %v", err)
	}
	if err = f.mgr.Run(selections, true); err != nil {
		t.Fatalf("accepted import refused: %v", err)
	}
	for f.mgr.Status().State == StateImporting {
	}
	if s := f.mgr.Status(); s.State != StateDone || s.Counts.Imported != 2 {
		t.Fatalf("unexpected result: %+v", s)
	}
}

func TestUnmatchedDMsOpenTheRealChat(t *testing.T) {
	f := newFixture(t)
	// Carol is known from a group chat; Dana and the two Eves only through Messenger's search.
	_, err := f.st.Tx(f.ctx, func(tx *store.Tx) error {
		return tx.SetPersonName("300", "Carol Known")
	})
	if err != nil {
		t.Fatal(err)
	}
	// As Messenger's search returns them: your existing chat with Dana, plus strangers with the same or a similar
	// name; and for Eve, only strangers.
	f.chats.search["Dana Found"] = []PersonOption{
		{RemoteID: "400", Name: "Dana Found", Source: "search", HasChat: true, IsContact: true},
		{RemoteID: "402", Name: "Dana Found", Source: "search", Context: "Lives in Springfield"},
		{RemoteID: "401", Name: "Dana Foundling", Source: "search"},
	}
	f.chats.search["Eve Twice"] = []PersonOption{
		{RemoteID: "500", Name: "Eve Twice", Source: "search"}, {RemoteID: "501", Name: "Eve Twice", Source: "search"},
	}
	dm := func(name string) exportThread {
		return exportThread{
			Participants: []string{name, "Pat Owner"}, ThreadName: name + "_0",
			Messages: []exportMessage{{SenderName: name, Timestamp: 1_700_000_000_000, Type: "text", Text: "hello", Media: []exportMedia{}, Reactions: []exportReaction{}}},
		}
	}
	zipPath := filepath.Join(f.dir, "export.zip")
	writeExport(t, zipPath, map[string]exportThread{
		"Carol Known_0.json": dm("Carol Known"), "Dana Found_1.json": dm("Dana Found"),
		"Eve Twice_2.json": dm("Eve Twice"), "Fay Nobody_3.json": dm("Fay Nobody"),
	}, nil)
	status := f.upload(zipPath)
	plans := map[string]ThreadPlan{}
	for _, tp := range status.Plan.Threads {
		plans[tp.Name] = tp
	}
	if p := plans["Carol Known"]; p.Suggested != "start" || p.SuggestedRemoteID != "300" || len(p.People) != 1 || p.People[0].Source != "contact" {
		t.Fatalf("Carol: %+v", p)
	}
	if p := plans["Dana Found"]; p.Suggested != "start" || p.SuggestedRemoteID != "400" || len(p.People) != 2 {
		t.Fatalf("Dana: the existing chat should be suggested over a same-name stranger: %+v", p)
	}
	if p := plans["Eve Twice"]; p.Suggested != "" || len(p.People) != 2 {
		t.Fatalf("Eve: strangers shouldn't be suggested: %+v", p)
	}
	if p := plans["Fay Nobody"]; p.Suggested != "" || len(p.People) != 0 {
		t.Fatalf("Fay: %+v", p)
	}

	status = f.runAndWait([]Selection{
		{File: "Carol Known_0.json", Action: ActionStart, RemoteID: "300"},
		{File: "Dana Found_1.json", Action: ActionStart, RemoteID: "400"},
		{File: "Eve Twice_2.json", Action: ActionSkip},
		{File: "Fay Nobody_3.json", Action: ActionSkip},
	})
	if status.State != StateDone || status.Counts.Imported != 2 {
		t.Fatalf("unexpected result: %+v", status)
	}
	if len(f.chats.started) != 2 || f.chats.started[0] != "300" || f.chats.started[1] != "400" {
		t.Fatalf("unexpected chats opened: %v", f.chats.started)
	}
	list, err := f.st.ListConversations(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Name == "Carol Known" && (c.ReadOnly || c.Preview != "hello") {
			t.Fatalf("Carol's history should be in the real, messageable chat: %+v", c)
		}
		if c.ReadOnly {
			t.Fatalf("no history-only chat should have been made: %+v", c)
		}
	}
}
