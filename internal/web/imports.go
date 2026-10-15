package web

import (
	"errors"
	"net/http"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/importer"
)

func (s *Server) importStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.imports.Status())
}

func (s *Server) importStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Size int64 `json:"size"`
	}
	if err := readJSON(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.imports.Start(req.Size); err != nil {
		s.fail(w, r, importError(err))
		return
	}
	writeJSON(w, s.imports.Status())
}

// importChunk appends one chunk. On a wrong offset (eg a retry of a chunk that did arrive), it answers 409 with the
// status, whose `received` says where to continue.
func (s *Server) importChunk(w http.ResponseWriter, r *http.Request) {
	offset, err := queryInt(r, "offset", -1)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, importer.MaxChunkBytes)
	if err = s.imports.Append(offset, r.Body); errors.Is(err, importer.ErrWrongOffset) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		writeJSON(w, s.imports.Status())
		return
	} else if err != nil {
		s.fail(w, r, importError(err))
		return
	}
	writeJSON(w, s.imports.Status())
}

func (s *Server) importAnalyze(w http.ResponseWriter, r *http.Request) {
	status, err := s.imports.Analyze(r.Context())
	if err != nil {
		s.fail(w, r, importError(err))
		return
	}
	writeJSON(w, status)
}

func (s *Server) importRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Selections         []importer.Selection `json:"selections"`
		AcceptUnrecognized bool                 `json:"accept_unrecognized"`
	}
	if err := readJSON(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.imports.Run(req.Selections, req.AcceptUnrecognized); err != nil {
		s.fail(w, r, importError(err))
		return
	}
	writeJSON(w, s.imports.Status())
}

func (s *Server) importDiscard(w http.ResponseWriter, r *http.Request) {
	if err := s.imports.Discard(); err != nil {
		s.fail(w, r, importError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// importError shows problems with the upload or its contents to the user, rather than as server errors.
func importError(err error) error {
	if importer.IsUserError(err) {
		return badRequest(err.Error())
	}
	return err
}
