package importer

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// Unrecognized is something in the export the importer doesn't know what to do with, and so wouldn't import. The
// import refuses to run past these unless told to, so new kinds of data get noticed and supported rather than
// silently dropped.
type Unrecognized struct {
	What  string `json:"what"`
	Count int    `json:"count"`
	// A few of the chats it was seen in.
	Chats []string `json:"chats"`
}

const failedMediaURI = "Failed to download media"

// What each level of the export's JSON is known to contain; anything else is reported.
var (
	knownThreadKeys   = keySet("participants", "threadName", "messages")
	knownMessageKeys  = keySet("senderName", "timestamp", "type", "text", "isUnsent", "media", "reactions")
	knownMediaKeys    = keySet("uri")
	knownReactionKeys = keySet("actor", "reaction")
	knownMessageTypes = keySet("text", "media", "link", "placeholder")
)

func keySet(keys ...string) map[string]bool {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}

type unrecognizedSet struct {
	byWhat map[string]*Unrecognized
}

func (u *unrecognizedSet) add(what, chat string) {
	if u.byWhat == nil {
		u.byWhat = make(map[string]*Unrecognized)
	}
	entry, ok := u.byWhat[what]
	if !ok {
		entry = &Unrecognized{What: what, Chats: []string{}}
		u.byWhat[what] = entry
	}
	entry.Count++
	if chat != "" && len(entry.Chats) < 3 && (len(entry.Chats) == 0 || entry.Chats[len(entry.Chats)-1] != chat) {
		entry.Chats = append(entry.Chats, chat)
	}
}

func (u *unrecognizedSet) list() []Unrecognized {
	out := []Unrecognized{}
	for _, entry := range u.byWhat {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].What < out[j].What })
	return out
}

// checkKeys reports JSON object keys the importer doesn't read, at every level of a thread file.
func checkKeys(data []byte, chat string, u *unrecognizedSet) error {
	var thread map[string]json.RawMessage
	if err := json.Unmarshal(data, &thread); err != nil {
		return err
	}
	unknownKeys(thread, knownThreadKeys, "chat", chat, u)
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(thread["messages"], &messages); err != nil {
		return err
	}
	for _, m := range messages {
		unknownKeys(m, knownMessageKeys, "message", chat, u)
		for field, known := range map[string]map[string]bool{"media": knownMediaKeys, "reactions": knownReactionKeys} {
			if raw, ok := m[field]; ok && string(raw) != "null" {
				var items []map[string]json.RawMessage
				if err := json.Unmarshal(raw, &items); err != nil {
					return fmt.Errorf("message %s: %w", field, err)
				}
				for _, item := range items {
					unknownKeys(item, known, field+" entry", chat, u)
				}
			}
		}
	}
	return nil
}

func unknownKeys(obj map[string]json.RawMessage, known map[string]bool, level, chat string, u *unrecognizedSet) {
	for key := range obj {
		if !known[key] {
			u.add(fmt.Sprintf("%s field %q", level, key), chat)
		}
	}
}

// checkContent reports values the importer would drop or misread, and files nothing refers to.
func (e *export) checkContent(u *unrecognizedSet) {
	referenced := make(map[string]bool)
	for _, t := range e.Threads {
		for _, m := range t.Messages {
			switch {
			case !knownMessageTypes[m.Type]:
				u.add(fmt.Sprintf("message type %q", m.Type), t.Name)
			case m.Type == "placeholder" && !m.IsUnsent:
				// Placeholders seen so far all stand in for unsent messages.
				u.add("placeholder message that isn't an unsent message", t.Name)
			case m.Text == "" && len(m.Media) == 0 && !m.IsUnsent:
				u.add(fmt.Sprintf("%q message with no text or media", m.Type), t.Name)
			}
			if m.Timestamp <= 0 {
				u.add("message without a timestamp", t.Name)
			}
			if m.SenderName == "" {
				u.add("message without a sender", t.Name)
			}
			for _, md := range m.Media {
				if f := e.mediaFile(md.URI); f != nil {
					referenced[path.Clean(f.Name)] = true
				} else if md.URI != failedMediaURI {
					u.add("media that isn't in the zip", t.Name)
				}
			}
			for _, r := range m.Reactions {
				if r.Actor == "" || r.Reaction == "" {
					u.add("reaction without a person or emoji", t.Name)
				}
			}
		}
	}
	for name := range e.media {
		if !referenced[name] {
			dir := "the top level"
			if i := strings.Index(name, "/"); i >= 0 {
				dir = name[:i+1]
			}
			u.add(fmt.Sprintf("file no message refers to, in %s", dir), "")
		}
	}
}
