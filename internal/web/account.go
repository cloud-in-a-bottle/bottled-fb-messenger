package web

import (
	"fmt"
	"net/http"
	"time"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/messenger"
)

type stateResponse struct {
	Account    messenger.Account    `json:"account"`
	LoginFlows []bridgev2.LoginFlow `json:"login_flows"`
	LoginStep  *bridgev2.LoginStep  `json:"login_step"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, stateResponse{
		Account:    s.svc.Account(r.Context()),
		LoginFlows: s.svc.LoginFlows(),
		LoginStep:  s.svc.LoginStep(),
	})
}

func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FlowID string `json:"flow_id"`
	}
	if err := readJSON(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	step, err := s.svc.StartLogin(r.Context(), req.FlowID)
	if err != nil {
		s.fail(w, r, loginError(err))
		return
	}
	writeJSON(w, step)
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fields map[string]string `json:"fields"`
	}
	if err := readJSON(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	step, err := s.svc.SubmitLogin(r.Context(), req.Fields)
	if err != nil {
		s.fail(w, r, loginError(err))
		return
	}
	writeJSON(w, step)
}

func (s *Server) loginWait(w http.ResponseWriter, r *http.Request) {
	step, err := s.svc.WaitLogin(r.Context())
	if err != nil {
		s.fail(w, r, loginError(err))
		return
	}
	writeJSON(w, step)
}

func (s *Server) loginCancel(w http.ResponseWriter, r *http.Request) {
	s.svc.CancelLogin()
	w.WriteHeader(http.StatusNoContent)
}

// loginError shows Meta's reasons for refusing a login to the user rather than treating them as server errors.
func loginError(err error) error {
	if err == messenger.ErrNoLogin {
		return err
	}
	return badRequest(fmt.Sprintf("Login failed: %s", err))
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Logout(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.Reconnect(r.Context()); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, unsubscribe := s.broker.Subscribe()
	defer unsubscribe()
	_, _ = fmt.Fprint(w, "event: hello\ndata: {}\n\n")
	flusher.Flush()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
		case evt := <-ch:
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Kind, evt.Data)
		}
		flusher.Flush()
	}
}
