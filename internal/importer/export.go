// Package importer imports Messenger's "secure storage" export (Privacy & safety › End-to-end encrypted chats ›
// Message storage › Download secure storage data on messenger.com): a zip of one JSON file per encrypted chat, plus
// the media they refer to. The export identifies people only by display name and has no message IDs, so chats are
// matched to conversations by name and messages are deduplicated by author, time and text.
package importer

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

type exportThread struct {
	Participants []string        `json:"participants"`
	ThreadName   string          `json:"threadName"`
	Messages     []exportMessage `json:"messages"`
}

type exportMessage struct {
	SenderName string           `json:"senderName"`
	Timestamp  int64            `json:"timestamp"`
	Type       string           `json:"type"`
	Text       string           `json:"text"`
	IsUnsent   bool             `json:"isUnsent"`
	Media      []exportMedia    `json:"media"`
	Reactions  []exportReaction `json:"reactions"`
}

type exportMedia struct {
	URI string `json:"uri"`
}

type exportReaction struct {
	Actor    string `json:"actor"`
	Reaction string `json:"reaction"`
}

// thread is one chat from the export.
type thread struct {
	// The JSON file's name in the zip, which identifies the thread within this export.
	File string
	// threadName without the "_<n>" suffix the export adds.
	Name         string
	Participants []string
	Messages     []exportMessage
}

var threadNameSuffix = regexp.MustCompile(`_\d+$`)

// export is a parsed export. Media stays in the zip until it's imported.
type export struct {
	zip     *zip.ReadCloser
	media   map[string]*zip.File
	Threads []thread
	// The account owner: the one person in every thread.
	SelfName string
	// What the importer can't handle, so wouldn't import.
	Unrecognized []Unrecognized
}

func openExport(zipPath string) (*export, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("not a zip file: %w", err)
	}
	e := &export{zip: zr, media: make(map[string]*zip.File)}
	var unrecognized unrecognizedSet
	for _, f := range zr.File {
		name := path.Clean(f.Name)
		if !strings.Contains(name, "/") && strings.HasSuffix(name, ".json") {
			t, err := readThread(f, &unrecognized)
			if err != nil {
				_ = zr.Close()
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
			e.Threads = append(e.Threads, t)
		} else if !f.FileInfo().IsDir() {
			e.media[name] = f
		}
	}
	if len(e.Threads) == 0 {
		_ = zr.Close()
		return nil, fmt.Errorf("no chats found: this doesn't look like a secure storage export")
	}
	sort.Slice(e.Threads, func(i, j int) bool { return e.Threads[i].File < e.Threads[j].File })
	e.SelfName = commonParticipant(e.Threads)
	e.checkContent(&unrecognized)
	e.Unrecognized = unrecognized.list()
	return e, nil
}

func (e *export) Close() error {
	return e.zip.Close()
}

func readThread(f *zip.File, unrecognized *unrecognizedSet) (thread, error) {
	r, err := f.Open()
	if err != nil {
		return thread{}, err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return thread{}, err
	}
	// Values of an unexpected type are an error rather than unrecognized: the file isn't what this was written for.
	var raw exportThread
	if err = json.Unmarshal(data, &raw); err != nil {
		return thread{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if raw.Participants == nil || raw.Messages == nil {
		return thread{}, fmt.Errorf("missing participants or messages")
	}
	if err = checkKeys(data, threadNameSuffix.ReplaceAllString(raw.ThreadName, ""), unrecognized); err != nil {
		return thread{}, fmt.Errorf("invalid JSON: %w", err)
	}
	sort.SliceStable(raw.Messages, func(i, j int) bool { return raw.Messages[i].Timestamp < raw.Messages[j].Timestamp })
	return thread{
		File:         f.Name,
		Name:         threadNameSuffix.ReplaceAllString(raw.ThreadName, ""),
		Participants: raw.Participants,
		Messages:     raw.Messages,
	}, nil
}

// commonParticipant is the name present in every thread, or "" if there isn't exactly one.
func commonParticipant(threads []thread) string {
	counts := make(map[string]int)
	for _, t := range threads {
		seen := make(map[string]bool)
		for _, p := range t.Participants {
			if !seen[p] {
				seen[p] = true
				counts[p]++
			}
		}
	}
	var found []string
	for name, n := range counts {
		if n == len(threads) {
			found = append(found, name)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// mediaFile finds a message's media in the zip. URIs look like "./media/<uuid>.jpeg"; ones Meta couldn't fetch
// when building the export read "Failed to download media".
func (e *export) mediaFile(uri string) *zip.File {
	return e.media[path.Clean(strings.TrimPrefix(uri, "./"))]
}

func (t thread) others(selfName string) []string {
	var out []string
	for _, p := range t.Participants {
		if p != selfName {
			out = append(out, p)
		}
	}
	return out
}

func (t thread) isGroup(selfName string) bool {
	return len(t.others(selfName)) != 1
}
