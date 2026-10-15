package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"path"
	"strings"

	_ "golang.org/x/image/webp"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/files"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/store"
)

// Messages from the encrypted protocol have second-precision timestamps where the export has milliseconds.
const duplicateToleranceMS = 2000

type Action string

const (
	ActionMatch Action = "match"
	// Open the Messenger chat with a person (Selection.FBID) and import into it.
	ActionStart Action = "start"
	ActionNew   Action = "new"
	ActionSkip  Action = "skip"
)

// Selection is what to do with one chat from the export.
type Selection struct {
	File           string `json:"file"`
	Action         Action `json:"action"`
	ConversationID int64  `json:"conversation_id"`
	FBID           string `json:"fbid"`
}

// Counts are an import's running totals.
type Counts struct {
	ThreadsDone  int `json:"threads_done"`
	ThreadsTotal int `json:"threads_total"`
	Imported     int `json:"imported"`
	Duplicates   int `json:"duplicates"`
	Media        int `json:"media"`
	MediaMissing int `json:"media_missing"`
}

type runner struct {
	chats Chats
	// Names resolved to people for the thread being imported.
	people   map[string]int64
	e        *export
	st       *store.Store
	fs       *files.Store
	counts   Counts
	progress func(Counts, []int64)
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))[:32]
}

// run imports the selected chats. Re-running it with the same export changes nothing: imported messages get IDs
// derived from their content, and the store ignores ones it already has.
func (r *runner) run(ctx context.Context, selections []Selection) error {
	byFile := make(map[string]thread)
	for _, t := range r.e.Threads {
		byFile[t.File] = t
	}
	var todo []Selection
	for _, s := range selections {
		if s.Action == ActionSkip {
			continue
		}
		if _, ok := byFile[s.File]; !ok {
			return invalidExport{fmt.Errorf("no chat %q in the export", s.File)}
		}
		if s.Action != ActionMatch && s.Action != ActionNew && s.Action != ActionStart {
			return invalidExport{fmt.Errorf("unknown action %q", s.Action)}
		}
		if s.Action == ActionStart && s.FBID == "" {
			return invalidExport{fmt.Errorf("no person to open a chat with for %q", s.File)}
		}
		todo = append(todo, s)
	}
	r.counts.ThreadsTotal = len(todo)
	for _, s := range todo {
		if err := ctx.Err(); err != nil {
			return err
		}
		t := byFile[s.File]
		if err := r.importThread(ctx, t, s); err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
		r.counts.ThreadsDone++
	}
	return nil
}

func (r *runner) importThread(ctx context.Context, t thread, s Selection) error {
	conversationID := s.ConversationID
	r.people = make(map[string]int64)
	if s.Action == ActionStart {
		var err error
		if conversationID, err = r.chats.StartChat(ctx, s.FBID); err != nil {
			return fmt.Errorf("opening the Messenger chat: %w", err)
		}
	}
	if s.Action == ActionNew {
		res, err := r.st.Tx(ctx, func(tx *store.Tx) error {
			var err error
			conversationID, err = r.newConversation(tx, t)
			return err
		})
		if err != nil {
			return err
		}
		r.progress(r.counts, res.Touched)
	}
	// Commit in batches so progress shows and a failure doesn't lose everything before it.
	const batch = 200
	for start := 0; start < len(t.Messages); start += batch {
		msgs := t.Messages[start:min(start+batch, len(t.Messages))]
		// Media goes into the file store before the transaction, so the transaction stays short.
		media := make([][]string, len(msgs))
		for i, m := range msgs {
			for _, md := range m.Media {
				sha, err := r.storeMedia(md.URI)
				if err != nil {
					return err
				}
				media[i] = append(media[i], sha)
			}
		}
		res, err := r.st.Tx(ctx, func(tx *store.Tx) error {
			if err := tx.ConversationExists(conversationID); err != nil {
				return err
			}
			// In a DM, the other participant is the DM's other person, even if the export spells their name
			// differently from Messenger's profile.
			if others := t.others(r.e.SelfName); len(others) == 1 {
				if _, known := r.people[others[0]]; !known {
					other, err := tx.OtherPerson(conversationID)
					if err != nil {
						return err
					} else if other != 0 {
						r.people[others[0]] = other
					}
				}
			}
			for i, m := range msgs {
				if err := r.importMessage(tx, conversationID, t, m, media[i]); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		// Media of messages that turned out to be duplicates isn't referenced by anything.
		for _, shas := range media {
			for _, sha := range shas {
				if sha == "" {
					continue
				}
				if used, err := r.st.FileReferenced(ctx, sha); err != nil {
					return err
				} else if !used {
					if err = r.fs.Delete([]string{sha}); err != nil {
						return err
					}
				}
			}
		}
		r.progress(r.counts, res.Touched)
	}
	return nil
}

func (r *runner) newConversation(tx *store.Tx, t thread) (int64, error) {
	kind := store.KindDM
	if t.isGroup(r.e.SelfName) {
		kind = store.KindGroup
	}
	key := hashKey(t.Name, strings.Join(t.Participants, "\x1f"))
	conversationID, err := tx.NewImportedConversation(key, kind)
	if err != nil {
		return 0, err
	}
	selfID, err := tx.SelfPerson()
	if err != nil {
		return 0, err
	}
	if _, err = tx.SetMembership(conversationID, selfID, "join"); err != nil {
		return 0, err
	}
	for _, name := range t.others(r.e.SelfName) {
		personID, err := tx.PersonByName(conversationID, name)
		if err != nil {
			return 0, err
		}
		if _, err = tx.SetMembership(conversationID, personID, "join"); err != nil {
			return 0, err
		}
		if kind == store.KindDM {
			if err = tx.SetConversationOtherPerson(conversationID, personID); err != nil {
				return 0, err
			}
		}
	}
	if kind == store.KindGroup {
		return conversationID, tx.SetConversationTitle(conversationID, t.Name)
	}
	return conversationID, nil
}

func (r *runner) person(tx *store.Tx, conversationID int64, name string) (int64, error) {
	if name == r.e.SelfName {
		return tx.SelfPerson()
	}
	if personID, ok := r.people[name]; ok {
		return personID, nil
	}
	return tx.PersonByName(conversationID, name)
}

func (r *runner) importMessage(tx *store.Tx, conversationID int64, t thread, m exportMessage, media []string) error {
	if m.Text == "" && len(m.Media) == 0 && !m.IsUnsent {
		return nil
	}
	authorID, err := r.person(tx, conversationID, m.SenderName)
	if err != nil {
		return err
	}
	body := m.Text
	if m.IsUnsent {
		// The export puts a "message unsent" placeholder in the text.
		body = ""
	}
	duplicate, err := tx.HasSimilarMessage(conversationID, authorID, m.Timestamp, duplicateToleranceMS, body)
	if err != nil {
		return err
	} else if duplicate {
		r.counts.Duplicates++
		return nil
	}
	// Photos sent together are separate messages in the export with the same sender and time, so the media's
	// content is part of what identifies a message.
	remoteID := "import:" + hashKey(m.SenderName, fmt.Sprint(m.Timestamp), m.Text, strings.Join(media, ","))
	if imported, err := tx.HasRemoteMessage(conversationID, remoteID); err != nil {
		return err
	} else if imported {
		// From an earlier import of this export.
		r.counts.Duplicates++
		return nil
	}
	eventID := func(part string) string { return "$i" + hashKey(remoteID, part) }
	base := store.NewPart{
		ConversationID: conversationID,
		AuthorID:       authorID,
		RemoteID:       remoteID,
		SentAt:         m.Timestamp,
		Kind:           "message",
		Source:         store.SourceImport,
	}
	var firstEvent string
	for i, sha := range media {
		p := base
		p.EventID, p.PartID = eventID(fmt.Sprintf("media-%d", i)), fmt.Sprintf("media-%d", i)
		p.Attachment = r.attachment(m.Media[i].URI, sha)
		p.MsgType = p.Attachment.MsgType
		if _, err = tx.PutPart(p); err != nil {
			return err
		}
		if firstEvent == "" {
			firstEvent = p.EventID
		}
	}
	if body != "" || firstEvent == "" {
		p := base
		p.EventID, p.PartID, p.MsgType, p.Body = eventID("text"), "text", "m.text", body
		if _, err = tx.PutPart(p); err != nil {
			return err
		}
		if firstEvent == "" {
			firstEvent = p.EventID
		}
	}
	if m.IsUnsent {
		if err = tx.Redact(firstEvent, m.Timestamp, store.RedactUnsend); err != nil {
			return err
		}
	}
	for _, reaction := range m.Reactions {
		reactorID, err := r.person(tx, conversationID, reaction.Actor)
		if err != nil {
			return err
		}
		reactionEvent := "$i" + hashKey(remoteID, "reaction", reaction.Actor, reaction.Reaction)
		if err = tx.PutReaction(reactionEvent, firstEvent, reactorID, reaction.Reaction, m.Timestamp+1); err != nil {
			return err
		}
	}
	r.counts.Imported++
	return nil
}

var mediaTypes = map[string]string{".jpeg": "image/jpeg", ".jpg": "image/jpeg", ".png": "image/png", ".gif": "image/gif",
	".webp": "image/webp", ".mp4": "video/mp4", ".mov": "video/quicktime", ".m4a": "audio/mp4", ".aac": "audio/aac",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".pdf": "application/pdf"}

func contentType(uri string) string {
	ext := strings.ToLower(path.Ext(uri))
	if ct, ok := mediaTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// storeMedia copies a message's media out of the zip, returning "" if the export doesn't include it.
func (r *runner) storeMedia(uri string) (string, error) {
	f := r.e.mediaFile(uri)
	if f == nil {
		r.counts.MediaMissing++
		return "", nil
	}
	sha, err := r.fs.PutStream(func(w io.Writer) error {
		src, err := f.Open()
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(w, src)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("media %s: %w", f.Name, err)
	}
	r.counts.Media++
	return sha, nil
}

func (r *runner) attachment(uri, sha string) *store.NewAttachment {
	ct := contentType(uri)
	a := &store.NewAttachment{ContentType: ct, FileSHA256: sha, MsgType: "m.file"}
	if f := r.e.mediaFile(uri); f != nil {
		a.Filename = path.Base(f.Name)
		a.Size = int64(f.UncompressedSize64)
	}
	switch {
	case strings.HasPrefix(ct, "image/"):
		a.MsgType = "m.image"
		if sha != "" {
			a.Width, a.Height = imageSize(r.e.mediaFile(uri))
		}
	case strings.HasPrefix(ct, "video/"):
		a.MsgType = "m.video"
	case strings.HasPrefix(ct, "audio/"):
		a.MsgType = "m.audio"
	}
	return a
}

func imageSize(f *zip.File) (int, int) {
	src, err := f.Open()
	if err != nil {
		return 0, 0
	}
	defer src.Close()
	head, _ := io.ReadAll(io.LimitReader(src, 1<<20))
	cfg, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}
