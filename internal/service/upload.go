package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/recipe"
	"github.com/tollwerk/lean-media/internal/store"
	"github.com/tollwerk/lean-media/internal/work"
)

// defaultUploadIdle is the longest time an upload may bring no data.
const defaultUploadIdle = 60 * time.Second

// Limits of a project beyond those the operator sets. They keep one project
// from taking the memory, the disk or the time of all others.
const (
	maxUploads      = 16
	maxOriginals    = 4096
	maxProjectJobs  = 10000
	maxRequestBody  = 64 << 10
	maxCrops        = 20
	maxWidths       = 50
	maxRenditions   = 200
	maxJobTime      = time.Hour
	minUploadRate   = 64 << 10 // bytes per second on average
	requestTimeout  = 30 * time.Second
	downloadTimeout = 60 * time.Second
)

// Errors of an upload.
var (
	errBadHash    = errors.New("the address must name the SHA-256 of the file in lowercase hex")
	errOtherHash  = errors.New("the content has another SHA-256 than the address")
	errIncomplete = errors.New("the file arrived incomplete")
	errNoRoom     = errors.New("too many bytes of originals wait in this project")
	errTooMany    = errors.New("too many uploads or originals in this project")
)

type mediumJobRequest struct {
	SHA256 string          `json:"sha256"`
	Recipe json.RawMessage `json:"recipe"`
}

// postMediumJob queues a job of a project for an uploaded medium.
func (s *Service) postMediumJob(w http.ResponseWriter, r *http.Request) {
	var req mediumJobRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil || !store.ValidHash(req.SHA256) {
		writeError(w, http.StatusBadRequest, "body must be {\"sha256\": \"…\", \"recipe\": {…}}")
		return
	}
	spec, err := readRecipe(req.Recipe)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(spec.Crops) > maxCrops || len(spec.Widths) > maxWidths || len(spec.Crops)*max(len(spec.Widths), 1) > maxRenditions {
		message := fmt.Sprintf("at most %d crops, %d widths and %d renditions", maxCrops, maxWidths, maxRenditions)
		writeError(w, http.StatusBadRequest, message)
		return
	}
	// stored in its normalized form, which has no repetitions
	normalized, err := json.Marshal(spec)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	j, err := s.accept("", req.SHA256, &spec, normalized)
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, j)
	case errors.Is(err, ErrNoOriginal):
		writeError(w, http.StatusNotFound, ErrNoOriginal.Error())
	case errors.Is(err, ErrQueueFull):
		writeError(w, http.StatusTooManyRequests, ErrQueueFull.Error())
	case errors.Is(err, recipe.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.Log.Error("job not accepted", "error", err)
		writeError(w, http.StatusInternalServerError, "job not accepted")
	}
}

// putOriginal takes the file of a project.
func (s *Service) putOriginal(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength < 0 || r.Header.Get("Content-Length") == "" {
		writeError(w, http.StatusLengthRequired, "the upload needs a Content-Length")
		return
	}
	control := http.NewResponseController(w)
	created, err := s.upload(r.PathValue("sha256"), r.ContentLength, &idleReader{
		r: r.Body, control: control, limit: s.uploadIdle,
		end: time.Now().Add(s.uploadIdle + time.Duration(r.ContentLength/minUploadRate)*time.Second),
	})
	// the server reads what is left of the body before it answers: not for long
	// after an error, and not at all after a stall
	rest := time.Time{}
	if err != nil {
		rest = time.Now()
		if !errors.Is(err, errIncomplete) {
			rest = rest.Add(s.uploadIdle)
		}
	}
	_ = control.SetReadDeadline(rest)
	switch {
	case err == nil && created:
		w.WriteHeader(http.StatusCreated)
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errBadHash):
		writeError(w, http.StatusBadRequest, errBadHash.Error())
	case errors.Is(err, analyze.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, errNoRoom), errors.Is(err, errTooMany):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, errOtherHash):
		writeError(w, http.StatusUnprocessableEntity, errOtherHash.Error())
	case errors.Is(err, errIncomplete):
		writeError(w, http.StatusRequestTimeout, errIncomplete.Error())
	default:
		s.Log.Error("upload not stored", "error", err)
		writeError(w, http.StatusInternalServerError, "file not stored")
	}
}

// idleReader ends a request whose body brings no data for a while, or so
// little that it would take far longer than its size explains.
type idleReader struct {
	r       io.Reader
	control *http.ResponseController
	end     time.Time
	limit   time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	// a server without deadlines still has those of the connection
	deadline := time.Now().Add(i.limit)
	if deadline.After(i.end) {
		deadline = i.end
	}
	_ = i.control.SetReadDeadline(deadline)
	n, err := i.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("%w: %w", errIncomplete, err)
	}

	return n, err
}

// upload stores a file under the hash of its content; created is false if the
// project has it already.
func (s *Service) upload(sha string, size int64, body io.Reader) (created bool, err error) {
	if !store.ValidHash(sha) {
		return false, errBadHash
	}
	for _, limit := range []int64{s.Analyzer.MaxBytes, s.maxOriginalBytes} {
		if limit > 0 && size > limit {
			return false, fmt.Errorf("%w: %d bytes", analyze.ErrTooLarge, size)
		}
	}
	s.mu.Lock()
	busy := s.uploading >= maxUploads
	if !busy {
		s.uploading++
	}
	s.mu.Unlock()
	if busy {
		return false, errTooMany
	}
	defer func() {
		s.mu.Lock()
		s.uploading--
		s.mu.Unlock()
	}()
	if s.Store.HasOriginal(sha) {
		// read all the same, so the answer is true and the connection stays usable
		return false, receive(io.Discard, body, sha, size)
	}
	if reserveErr := s.reserve(size); reserveErr != nil {
		return false, reserveErr
	}
	defer func() {
		s.mu.Lock()
		s.reserved -= size
		s.mu.Unlock()
	}()
	staging, err := work.New(s.Store.StagingDir(), "")
	if err != nil {
		return false, err
	}
	defer func() { _ = staging.Close() }()
	f, err := os.OpenFile(filepath.Join(staging.Path, store.OriginalName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, fmt.Errorf("upload: %w", err)
	}
	err = receive(f, body, sha, size)
	if err == nil {
		// a crash must not leave an original with other content than its hash says
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	s.submitting.Lock()
	defer s.submitting.Unlock()

	return s.Store.InstallOriginal(sha, staging.Path, s.Now())
}

// receive copies a body of a known size and checks its hash.
func receive(w io.Writer, body io.Reader, sha string, size int64) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(body, size))
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	if n != size {
		return errIncomplete
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		return errOtherHash
	}

	return nil
}

// reserve makes room for an upload within the limit of the project.
func (s *Service) reserve(size int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	originals, err := s.Store.Originals()
	if err != nil {
		return err
	}
	if len(originals) >= maxOriginals {
		return errTooMany
	}
	if s.maxOriginalBytes > 0 {
		used := s.reserved
		for _, o := range originals {
			used += o.Bytes
		}
		if used > s.maxOriginalBytes-size {
			return errNoRoom
		}
	}
	s.reserved += size

	return nil
}

// dropOriginal removes an original no unfinished job needs. The caller holds
// submitting.
func (s *Service) dropOriginal(sha string) {
	if !s.uploads || s.wanted(sha) {
		return
	}
	if err := s.Store.RemoveOriginal(sha); err != nil {
		s.Log.Error("original not removed", "error", err)
	}
}

// wanted is true while an unfinished job needs the original of a medium.
func (s *Service) wanted(sha string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for task := range s.unfinished {
		if strings.HasPrefix(task, sha) {
			return true
		}
	}

	return false
}

// expireOriginals removes the originals that arrived before a time together
// with their waiting jobs, which then have nothing to work on. A medium at work
// stays until its job has ended.
func (s *Service) expireOriginals(before time.Time) {
	s.submitting.Lock()
	defer s.submitting.Unlock()
	s.expireIdle(before)
}

// expireIdle does the work of expireOriginals. The caller holds submitting.
func (s *Service) expireIdle(before time.Time) {
	originals, err := s.Store.Originals()
	if err != nil {
		s.Log.Error("expiry of originals", "error", err)
		return
	}
	expired := map[string]bool{}
	for _, o := range originals {
		if !o.Arrived.Before(before) || s.running[o.SHA256] > 0 {
			continue
		}
		if removeErr := s.Store.RemoveOriginal(o.SHA256); removeErr != nil {
			s.Log.Error("original not removed", "error", removeErr)
			continue
		}
		expired[o.SHA256] = true
	}
	if len(expired) == 0 {
		return
	}
	jobs, err := s.Store.Unfinished()
	if err != nil {
		s.Log.Error("expiry of originals", "error", err)
		return
	}
	for i := range jobs {
		if !expired[jobs[i].SHA256] {
			continue
		}
		if err := s.Store.RemoveJob(jobs[i].ID); err != nil {
			s.Log.Error("job not removed", "job", jobs[i].ID, "error", err)
		}
		s.unmark(jobs[i].ID)
	}
	s.Log.Info("originals expired", "count", len(expired))
}

// full is true while the results of a project take the space they may have. Its
// jobs wait then, so nothing is lost: the project fetches and deletes results,
// or they expire.
func (s *Service) full() bool {
	if s.maxOriginalBytes <= 0 {
		return false
	}
	used, err := s.Store.ResultBytes()
	if err != nil {
		s.Log.Error("size of the results", "error", err)
	}

	return used >= s.maxOriginalBytes
}

// expireAbandoned removes the expired data of projects without a token.
func expireAbandoned(parent store.Store, known map[string]bool, before time.Time, log *slog.Logger) {
	names, err := parent.Projects()
	if err != nil {
		log.Error("expiry", "error", err)
	}
	for _, name := range names {
		if known[name] {
			continue
		}
		project := parent.Project(name)
		_, sweepErr := work.Sweep(project.StagingDir(), "")
		if err := errors.Join(sweepErr, project.ExpireAbandoned(before)); err != nil {
			log.Error("expiry of a project without token", "project", name, "error", err)
		}
	}
}

// redact takes the directories of the service out of a message for a project.
func (s *Service) redact(message string) string {
	temp := s.Analyzer.TempDir
	if temp == "" {
		temp = os.TempDir()
	}
	for _, dir := range []struct{ path, name string }{{s.Store.Dir, "store"}, {temp, "temp"}} {
		if abs, err := filepath.Abs(dir.path); err == nil {
			message = strings.ReplaceAll(message, abs, dir.name)
		}
		if filepath.IsAbs(dir.path) {
			continue
		}
		message = strings.ReplaceAll(message, filepath.Clean(dir.path)+string(filepath.Separator), dir.name+"/")
	}

	return message
}
