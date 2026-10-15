// Package web serves the chat UI and its JSON API.
package web

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strconv"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/config"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/events"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/files"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/importer"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/messenger"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/store"
)

//go:embed static
var staticFS embed.FS

type Server struct {
	cfg     config.Config
	svc     *messenger.Service
	store   *store.Store
	files   *files.Store
	broker  *events.Broker
	imports *importer.Manager
	log     zerolog.Logger
}

func New(cfg config.Config, svc *messenger.Service, st *store.Store, fs *files.Store, broker *events.Broker, imports *importer.Manager, log zerolog.Logger) http.Handler {
	s := &Server{cfg: cfg, svc: svc, store: st, files: fs, broker: broker, imports: imports, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, healthResponse{Status: "ok"})
	})
	mux.HandleFunc("GET /{$}", s.index)
	mux.Handle("GET /static/", http.FileServerFS(staticFS))

	mux.HandleFunc("GET /api/state", s.state)
	mux.HandleFunc("POST /api/login/start", s.loginStart)
	mux.HandleFunc("POST /api/login/submit", s.loginSubmit)
	mux.HandleFunc("POST /api/login/wait", s.loginWait)
	mux.HandleFunc("POST /api/login/cancel", s.loginCancel)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/reconnect", s.reconnect)
	mux.HandleFunc("GET /api/events", s.events)

	mux.HandleFunc("GET /api/conversations", s.conversations)
	mux.HandleFunc("POST /api/conversations", s.newConversation)
	mux.HandleFunc("GET /api/conversations/{id}", s.conversation)
	mux.HandleFunc("GET /api/conversations/{id}/messages", s.messages)
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.send)
	mux.HandleFunc("POST /api/conversations/{id}/read", s.markRead)
	mux.HandleFunc("POST /api/conversations/{id}/typing", s.typing)
	mux.HandleFunc("POST /api/messages/{id}/reaction", s.react)
	mux.HandleFunc("POST /api/messages/{id}/edit", s.edit)
	mux.HandleFunc("DELETE /api/messages/{id}", s.unsend)
	mux.HandleFunc("POST /api/messages/{id}/retry", s.retry)
	mux.HandleFunc("POST /api/messages/{id}/discard", s.discard)
	mux.HandleFunc("GET /api/messages/{id}/location", s.location)
	mux.HandleFunc("GET /api/attachments/{id}", s.attachment)
	mux.HandleFunc("GET /api/files/{sha}", s.file)
	mux.HandleFunc("GET /api/search", s.search)
	mux.HandleFunc("GET /api/contacts", s.contacts)
	mux.HandleFunc("GET /api/people/search", s.searchPeople)
	mux.HandleFunc("GET /api/storage", s.storage)
	mux.HandleFunc("GET /api/import", s.importStatus)
	mux.HandleFunc("POST /api/import", s.importStart)
	mux.HandleFunc("PUT /api/import/chunk", s.importChunk)
	mux.HandleFunc("POST /api/import/analyze", s.importAnalyze)
	mux.HandleFunc("POST /api/import/run", s.importRun)
	mux.HandleFunc("DELETE /api/import", s.importDiscard)
	return mux
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(staticFS, "static/index.html")
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

type healthResponse struct {
	Status string `json:"status"`
}

type errorBody struct {
	Detail string `json:"detail"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		panic(err)
	}
}

func writeError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Detail: detail})
}

// fail reports err: 404 for missing rows, 409 for a missing login, 400 with the bridge's message for its errors,
// and 500 (logged) for anything else.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var respErr bridgev2.RespError
	var statusErr bridgev2.MessageStatus
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrReadOnly):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messenger.ErrNoLogin):
		writeError(w, http.StatusConflict, err.Error())
	case errors.As(err, &respErr):
		writeError(w, http.StatusBadRequest, respErr.Err)
	case errors.As(err, &statusErr):
		writeError(w, http.StatusBadRequest, statusErr.Error())
	case errors.As(err, new(clientError)):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.log.Err(err).Str("path", r.URL.Path).Msg("Request failed")
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

type clientError struct{ msg string }

func (e clientError) Error() string { return e.msg }

func badRequest(msg string) error { return clientError{msg} }

func readJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return badRequest("invalid JSON body: " + err.Error())
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, badRequest("invalid id")
	}
	return id, nil
}

func queryInt(r *http.Request, name string, fallback int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, badRequest("invalid " + name)
	}
	return v, nil
}
