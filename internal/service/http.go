package service

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/recipe"
	"github.com/tollwerk/lean-media/internal/store"
	"github.com/tollwerk/lean-media/internal/tools"
)

// maxBody bounds the size of a request body.
const maxBody = 1 << 20

// Handler returns the HTTP interface of the service. statuses is the result
// of the self-test at start.
func (s *Service) Handler(statuses []tools.Status) http.Handler {
	s.init()
	mux := http.NewServeMux()
	if s.uploads {
		mux.HandleFunc("PUT /media/{sha256}/original", s.putOriginal)
		mux.HandleFunc("POST /jobs", s.postMediumJob)
		// the errors of a project are JSON, also for an unknown address
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, http.StatusNotFound, "not found")
		})
	} else {
		mux.HandleFunc("POST /jobs", s.postJob)
	}
	mux.HandleFunc("GET /jobs/{id}", s.getJob)
	mux.HandleFunc("GET /media/{sha256}", s.getMedium)
	mux.HandleFunc("GET /media/{sha256}/files/{recipe}/{file}", s.getFile)
	mux.HandleFunc("DELETE /media/{sha256}/results/{recipe}", s.deleteResult)
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, statuses)
	})
	mux.Handle("GET /health", health(statuses))

	return mux
}

// health answers with the outcome of the self-test.
func health(statuses []tools.Status) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		failing := tools.Failing(statuses)
		if len(failing) > 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "failing": failing})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

type jobRequest struct {
	Path   string          `json:"path"`
	Recipe json.RawMessage `json:"recipe"`
}

func (s *Service) postJob(w http.ResponseWriter, r *http.Request) {
	var req jobRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil || req.Path == "" {
		writeError(w, http.StatusBadRequest, "body must be {\"path\": \"…\", \"recipe\": {…}}")
		return
	}
	j, err := s.Submit(req.Path, req.Recipe)
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, j)
	case errors.Is(err, ErrForbidden):
		// one answer whatever the reason, so it reveals nothing outside the roots
		s.Log.Info("job refused", "error", err)
		writeError(w, http.StatusForbidden, ErrForbidden.Error())
	case errors.Is(err, fs.ErrNotExist):
		writeError(w, http.StatusNotFound, "no such file")
	case errors.Is(err, analyze.ErrNotRegular):
		writeError(w, http.StatusBadRequest, "path names no regular file")
	case errors.Is(err, recipe.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrQueueFull):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, analyze.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	default:
		s.Log.Error("job not accepted", "path", req.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "job not accepted")
	}
}

func (s *Service) getJob(w http.ResponseWriter, r *http.Request) {
	j, err := s.Store.Job(r.PathValue("id"))
	if err != nil {
		s.notFound(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Service) getMedium(w http.ResponseWriter, r *http.Request) {
	doc, err := s.Store.Document(r.PathValue("sha256"))
	if err != nil {
		s.notFound(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (s *Service) deleteResult(w http.ResponseWriter, r *http.Request) {
	if err := s.Delete(r.PathValue("sha256"), r.PathValue("recipe")); err != nil {
		s.notFound(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) getFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	f, err := s.Store.Open(r.PathValue("sha256"), r.PathValue("recipe"), name)
	if err != nil {
		s.notFound(w, err)
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		s.notFound(w, err)
		return
	}
	if mime, ok := contentTypes[filepath.Ext(name)]; ok {
		w.Header().Set("Content-Type", mime)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// an SVG opened on its own must not run scripts or load anything
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

var contentTypes = map[string]string{
	".jpg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".jxl": "image/jxl", ".svg": "image/svg+xml",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".m4a": "audio/mp4", ".mov": "video/quicktime",
}

func (s *Service) notFound(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.Log.Error("store", "error", err)
	writeError(w, http.StatusInternalServerError, "store error")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
