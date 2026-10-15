package importer

import (
	"strings"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/store"
)

// ThreadPlan is one chat in the export and where it's proposed to go.
type ThreadPlan struct {
	File     string   `json:"file"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Others   []string `json:"others"`
	Messages int      `json:"messages"`
	FirstAt  int64    `json:"first_at"`
	LastAt   int64    `json:"last_at"`
	// The proposed existing conversation, or 0 if none matched.
	MatchID   int64  `json:"match_id"`
	MatchName string `json:"match_name,omitempty"`
	// For a DM with no conversation here yet: Messenger users with the other person's name, whose chat could be
	// opened and imported into. Suggested is set when there's exactly one.
	People            []PersonOption `json:"people"`
	Suggested         string         `json:"suggested,omitempty"`
	SuggestedRemoteID string         `json:"suggested_remote_id,omitempty"`
}

// PersonOption is someone an unmatched DM could be with.
type PersonOption struct {
	RemoteID string `json:"remote_id"`
	Name     string `json:"name"`
	// "contact" if this server already knows them (eg from a group chat), "search" if found by Messenger's search.
	Source string `json:"source"`
	// From the search: whether you already have a chat with them, whether Messenger counts them as connected to
	// you (vs anyone on Facebook), and the line it shows under their name.
	HasChat   bool   `json:"has_chat"`
	IsContact bool   `json:"is_contact"`
	Context   string `json:"context,omitempty"`
}

// Plan describes an uploaded export. Chats without messages are left out.
type Plan struct {
	SelfName     string       `json:"self_name"`
	Threads      []ThreadPlan `json:"threads"`
	EmptyThreads int          `json:"empty_threads"`
	// Data the import would leave out. Running it then needs explicit acceptance.
	Unrecognized []Unrecognized `json:"unrecognized"`
}

func normalizeName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func makePlan(e *export, candidates []store.MatchCandidate) Plan {
	plan := Plan{SelfName: e.SelfName, Threads: []ThreadPlan{}, Unrecognized: e.Unrecognized}
	for _, t := range e.Threads {
		if len(t.Messages) == 0 {
			plan.EmptyThreads++
			continue
		}
		tp := ThreadPlan{
			File:     t.File,
			Name:     t.Name,
			Kind:     string(store.KindDM),
			Others:   t.others(e.SelfName),
			Messages: len(t.Messages),
			FirstAt:  t.Messages[0].Timestamp,
			LastAt:   t.Messages[len(t.Messages)-1].Timestamp,
			People:   []PersonOption{},
		}
		if t.isGroup(e.SelfName) {
			tp.Kind = string(store.KindGroup)
		}
		if best := bestMatch(tp, candidates); best != nil {
			tp.MatchID, tp.MatchName = best.ConversationID, best.Name
		}
		plan.Threads = append(plan.Threads, tp)
	}
	return plan
}

// bestMatch proposes a conversation for a chat: for a DM, one with the same other person; for a group, one with
// the same title, else one sharing at least half (and at least two) of its members. Live conversations win over
// deleted ones (which the bridge leaves behind when a chat moves to encryption), then more recent ones.
func bestMatch(tp ThreadPlan, candidates []store.MatchCandidate) *store.MatchCandidate {
	var best *store.MatchCandidate
	bestScore := 0
	for i := range candidates {
		c := &candidates[i]
		if string(c.Kind) != tp.Kind {
			continue
		}
		score := 0
		if tp.Kind == string(store.KindDM) {
			if normalizeName(c.OtherName) == normalizeName(tp.Others[0]) {
				score = 100
			}
		} else if c.Title != "" && normalizeName(c.Title) == normalizeName(tp.Name) {
			score = 100
		} else {
			members := make(map[string]bool)
			for _, m := range c.MemberNames {
				members[normalizeName(m)] = true
			}
			shared := 0
			for _, o := range tp.Others {
				if members[normalizeName(o)] {
					shared++
				}
			}
			if shared >= 2 && shared*2 >= len(tp.Others) {
				score = 50 * shared / len(tp.Others)
			}
		}
		if score == 0 {
			continue
		}
		if !c.Deleted {
			score += 10
		}
		if best == nil || score > bestScore || (score == bestScore && c.LastMessageAt > best.LastMessageAt) {
			best, bestScore = c, score
		}
	}
	return best
}
