package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/rs/zerolog"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/events"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/files"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/store"
)

// The OpenHost router buffers each request body in memory, so uploads come in chunks of at most this size.
const MaxChunkBytes = 8 << 20

type State string

const (
	StateIdle      State = "idle"
	StateUploading State = "uploading"
	StateReady     State = "ready"
	StateImporting State = "importing"
	StateDone      State = "done"
	StateFailed    State = "failed"
)

// Status is the import's progress, as shown in settings and pushed as "import" events.
type Status struct {
	State State `json:"state"`
	// While uploading: bytes received so far, of Total.
	Received int64  `json:"received"`
	Total    int64  `json:"total"`
	Plan     *Plan  `json:"plan,omitempty"`
	Counts   Counts `json:"counts"`
	Error    string `json:"error,omitempty"`
}

var (
	ErrBusy         = errors.New("an import is already running")
	ErrWrongOffset  = errors.New("chunk doesn't continue the upload")
	ErrNotReady     = errors.New("the upload isn't complete")
	ErrNotLoggedIn  = errors.New("log in to Messenger before importing, so chats can be matched to your account")
	ErrUnrecognized = errors.New("the export has data this importer doesn't recognize and would leave out; " +
		"confirm to import without it")
)

// invalidExport is a problem with the uploaded file itself.
type invalidExport struct{ err error }

func (e invalidExport) Error() string { return e.err.Error() }
func (e invalidExport) Unwrap() error { return e.err }

// IsUserError reports whether err is about what the user did or uploaded, as opposed to a failure here.
func IsUserError(err error) bool {
	for _, sentinel := range []error{ErrBusy, ErrWrongOffset, ErrNotReady, ErrNotLoggedIn, ErrUnrecognized} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return errors.As(err, new(invalidExport))
}

// Chats lets the importer find people on Messenger and open chats with them, so history for a chat this server
// hasn't seen yet can go into the real chat.
type Chats interface {
	SearchPeople(ctx context.Context, name string) ([]PersonOption, error)
	StartChat(ctx context.Context, fbid string) (int64, error)
}

// Manager runs one import at a time. The upload survives restarts (it's resumed from the size on disk); the
// analysis is redone on demand.
type Manager struct {
	dir    string
	st     *store.Store
	fs     *files.Store
	broker *events.Broker
	chats  Chats
	log    zerolog.Logger

	mu     sync.Mutex
	status Status
}

type uploadMeta struct {
	Total int64 `json:"total"`
}

func NewManager(dir string, st *store.Store, fs *files.Store, broker *events.Broker, chats Chats, log zerolog.Logger) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m := &Manager{dir: dir, st: st, fs: fs, broker: broker, chats: chats, log: log, status: Status{State: StateIdle}}
	var meta uploadMeta
	if data, err := os.ReadFile(m.metaPath()); err == nil {
		if err = json.Unmarshal(data, &meta); err != nil {
			return nil, fmt.Errorf("reading upload state: %w", err)
		}
		m.status = Status{State: StateUploading, Received: m.received(), Total: meta.Total}
	}
	return m, nil
}

func (m *Manager) zipPath() string  { return filepath.Join(m.dir, "export.zip") }
func (m *Manager) metaPath() string { return filepath.Join(m.dir, "export.json") }

func (m *Manager) received() int64 {
	info, err := os.Stat(m.zipPath())
	if err != nil {
		return 0
	}
	return info.Size()
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

func (m *Manager) setLocked(s Status) {
	m.status = s
	m.broker.Publish("import", s)
}

// Start begins a new upload of total bytes, discarding any previous one.
func (m *Manager) Start(total int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.State == StateImporting {
		return ErrBusy
	}
	if total <= 0 {
		return invalidExport{fmt.Errorf("invalid size")}
	}
	if err := m.removeFiles(); err != nil {
		return err
	}
	data, _ := json.Marshal(uploadMeta{Total: total})
	if err := os.WriteFile(m.metaPath(), data, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(m.zipPath(), nil, 0o600); err != nil {
		return err
	}
	m.setLocked(Status{State: StateUploading, Total: total})
	return nil
}

// Append adds a chunk at offset, which must be the number of bytes received so far.
func (m *Manager) Append(offset int64, chunk io.Reader) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.State != StateUploading {
		return ErrNotReady
	}
	if offset != m.status.Received {
		return ErrWrongOffset
	}
	f, err := os.OpenFile(m.zipPath(), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(chunk, MaxChunkBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > MaxChunkBytes || offset+n > m.status.Total {
		// Drop a partial or oversized write, so the client can resend the chunk.
		_ = os.Truncate(m.zipPath(), offset)
		if err = errors.Join(copyErr, closeErr); err == nil {
			err = invalidExport{fmt.Errorf("chunk too large or past the end of the upload")}
		}
		return err
	}
	m.status.Received = offset + n
	m.broker.Publish("import", m.status)
	return nil
}

// Analyze reads a complete upload and proposes where each chat goes.
func (m *Manager) Analyze(ctx context.Context) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.status.State {
	case StateUploading:
		if m.status.Received != m.status.Total {
			return m.status, ErrNotReady
		}
	case StateReady, StateFailed:
		if m.received() == 0 {
			return m.status, ErrNotReady
		}
	default:
		return m.status, ErrNotReady
	}
	plan, err := m.analyze(ctx)
	if err != nil {
		return m.status, err
	}
	m.setLocked(Status{State: StateReady, Received: m.status.Total, Total: m.status.Total, Plan: &plan})
	return m.status, nil
}

func (m *Manager) analyze(ctx context.Context) (Plan, error) {
	e, err := openExport(m.zipPath())
	if err != nil {
		return Plan{}, invalidExport{err}
	}
	defer e.Close()
	if err = m.resolveSelf(ctx, e); err != nil {
		return Plan{}, err
	}
	candidates, err := m.st.MatchCandidates(ctx)
	if err != nil {
		return Plan{}, err
	}
	plan := makePlan(e, candidates)
	return plan, m.findPeople(ctx, &plan)
}

// findPeople looks up the other person of each DM that matched no conversation: among people this server knows,
// else with Messenger's search. Only exact name matches count.
func (m *Manager) findPeople(ctx context.Context, plan *Plan) error {
	contacts, err := m.st.Contacts(ctx)
	if err != nil {
		return err
	}
	for i := range plan.Threads {
		tp := &plan.Threads[i]
		if tp.MatchID != 0 || tp.Kind != string(store.KindDM) {
			continue
		}
		want := normalizeName(tp.Others[0])
		for _, c := range contacts {
			if normalizeName(c.Name) == want {
				tp.People = append(tp.People, PersonOption{FBID: c.FBID, Name: c.Name, Source: "contact"})
			}
		}
		if len(tp.People) == 0 {
			found, err := m.chats.SearchPeople(ctx, tp.Others[0])
			if err != nil {
				return fmt.Errorf("searching Messenger for %s: %w", tp.Others[0], err)
			}
			for _, p := range found {
				if normalizeName(p.Name) == want {
					tp.People = append(tp.People, p)
				}
			}
		}
		// Search covers everyone on Facebook, so a common name has strangers too. Suggest only someone you already
		// have a chat with or are connected to, and only if there's exactly one such person.
		var known []PersonOption
		for _, p := range tp.People {
			if p.Source == "contact" || p.HasChat || p.IsContact {
				known = append(known, p)
			}
		}
		if len(known) == 1 {
			tp.Suggested = string(ActionStart)
			tp.SuggestedFBID = known[0].FBID
		}
	}
	return nil
}

// resolveSelf settles which participant is the owner: the one in every chat, or, if that's ambiguous (eg an
// export of a single chat), the one with the owner's name.
func (m *Manager) resolveSelf(ctx context.Context, e *export) error {
	selfName, err := m.st.SelfName(ctx)
	if err != nil {
		return err
	} else if selfName == "" {
		return ErrNotLoggedIn
	}
	if e.SelfName != "" {
		return nil
	}
	for _, t := range e.Threads {
		found := false
		for _, p := range t.Participants {
			found = found || p == selfName
		}
		if !found {
			return invalidExport{fmt.Errorf("couldn't tell which participant is you: your name (%q) isn't in every chat", selfName)}
		}
	}
	e.SelfName = selfName
	return nil
}

// Run imports the analyzed upload in the background. If the export has data the importer doesn't recognize, it
// only runs with acceptUnrecognized, as that data won't be imported.
func (m *Manager) Run(selections []Selection, acceptUnrecognized bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.State != StateReady {
		return ErrNotReady
	}
	if len(m.status.Plan.Unrecognized) > 0 && !acceptUnrecognized {
		return ErrUnrecognized
	}
	s := m.status
	s.State = StateImporting
	s.Counts = Counts{}
	m.setLocked(s)
	go m.run(selections)
	return nil
}

func (m *Manager) run(selections []Selection) {
	ctx := m.log.WithContext(context.Background())
	counts, err := m.runImport(ctx, selections)
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Counts = counts
	if err != nil {
		m.log.Err(err).Msg("Import failed")
		s.State, s.Error = StateFailed, err.Error()
	} else {
		s.State, s.Plan = StateDone, nil
		if err = m.removeFiles(); err != nil {
			m.log.Err(err).Msg("Failed to delete imported export")
		}
	}
	m.setLocked(s)
}

func (m *Manager) runImport(ctx context.Context, selections []Selection) (Counts, error) {
	e, err := openExport(m.zipPath())
	if err != nil {
		return Counts{}, err
	}
	defer e.Close()
	if err = m.resolveSelf(ctx, e); err != nil {
		return Counts{}, err
	}
	r := &runner{chats: m.chats, e: e, st: m.st, fs: m.fs, progress: func(c Counts, touched []int64) {
		m.mu.Lock()
		m.status.Counts = c
		m.broker.Publish("import", m.status)
		m.mu.Unlock()
		for _, id := range touched {
			m.broker.Publish("conversation", events.ConversationChanged{ConversationID: id})
		}
	}}
	err = r.run(ctx, selections)
	return r.counts, err
}

// Discard drops the upload.
func (m *Manager) Discard() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status.State == StateImporting {
		return ErrBusy
	}
	if err := m.removeFiles(); err != nil {
		return err
	}
	m.setLocked(Status{State: StateIdle})
	return nil
}

func (m *Manager) removeFiles() error {
	for _, p := range []string{m.zipPath(), m.metaPath()} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
