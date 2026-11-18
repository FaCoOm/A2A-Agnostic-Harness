// Package store implements durable task/attempt records, principal-scoped
// idempotent request admission, cross-route safety checks, and sequence-bound
// approval tracking.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

var (
	ErrNotFound        = errors.New("task not found")
	ErrUnauthorized    = errors.New("principal is not authorized for this task")
	ErrPayloadMismatch = errors.New("requestId reused with different payload")
	ErrRouteConflict   = errors.New("cross-route dispatch blocked while attempt is active or unreconciled")
	ErrStaleAttempt    = errors.New("attemptId does not match current active attempt")
	ErrTaskTerminal    = errors.New("task is already in a terminal state")
	ErrApprovalReplay  = errors.New("approval answer rejected: mismatched or already answered sequence")
)

// TaskRecord captures the durable state of a delegated task and its active attempt.
type TaskRecord struct {
	TaskID           string                      `json:"taskId"`
	ContextID        string                      `json:"contextId"`
	PrincipalID      string                      `json:"principalId"`
	RequestID        string                      `json:"requestId"`
	PayloadHash      string                      `json:"payloadHash"`
	Route            contracts.Route             `json:"route"`
	CurrentAttemptID string                      `json:"currentAttemptId"`
	AGYSessionID     string                      `json:"agySessionId,omitempty"`
	Request          contracts.DelegationRequest `json:"request"`
	Status           contracts.ExecutionStatus   `json:"status"`
	NextQuestionSeq  int64                       `json:"nextQuestionSeq"`
	Questions        []contracts.ApprovalQuestion `json:"questions,omitempty"`
	Manifest         *contracts.ResultManifest   `json:"manifest,omitempty"`
	CreatedAt        time.Time                   `json:"createdAt"`
	UpdatedAt        time.Time                   `json:"updatedAt"`
}

type persistedState struct {
	Tasks        map[string]*TaskRecord `json:"tasks"`
	Idempotency  map[string]string      `json:"idempotency"` // principalID + ":" + requestID -> taskID
}

// Store manages task records in memory with optional atomic JSON persistence.
type Store struct {
	mu          sync.RWMutex
	filePath    string
	tasks       map[string]*TaskRecord
	idempotency map[string]string
}

// New creates an initialized Store. If filePath is non-empty and exists on disk,
// existing state is loaded; otherwise an empty store is returned.
func New(filePath string) (*Store, error) {
	s := &Store{
		filePath:    filePath,
		tasks:       make(map[string]*TaskRecord),
		idempotency: make(map[string]string),
	}
	if filePath != "" {
		if err := s.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return s, nil
}

// Load restores store state from disk if filePath is configured.
func (s *Store) Load() error {
	if s.filePath == "" {
		return nil
	}
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return err
	}
	var ps persistedState
	if err := json.Unmarshal(data, &ps); err != nil {
		return fmt.Errorf("unmarshal store state: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ps.Tasks != nil {
		s.tasks = ps.Tasks
	}
	if ps.Idempotency != nil {
		s.idempotency = ps.Idempotency
	}
	return nil
}

// Save writes store state atomically via a temporary file and rename.
func (s *Store) Save() error {
	if s.filePath == "" {
		return nil
	}
	return s.CreateSnapshot(s.filePath)
}

// CreateSnapshot atomically writes a consistent state backup to destPath.
func (s *Store) CreateSnapshot(destPath string) error {
	if destPath == "" {
		return errors.New("snapshot destination path is required")
	}
	s.mu.RLock()
	ps := persistedState{
		Tasks:       s.tasks,
		Idempotency: s.idempotency,
	}
	raw, err := json.MarshalIndent(ps, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("marshal store state: %w", err)
	}
	return writeJSONAtomic(destPath, raw)
}

// RestoreSnapshot replaces current state with the verified snapshot at srcPath
// and persists it to the store's configured filePath (if any).
func (s *Store) RestoreSnapshot(srcPath string) error {
	if srcPath == "" {
		return errors.New("snapshot source path is required")
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return fmt.Errorf("read snapshot %s: %w", srcPath, err)
	}
	var ps persistedState
	if err := json.Unmarshal(data, &ps); err != nil {
		return fmt.Errorf("unmarshal snapshot: %w", err)
	}
	if ps.Tasks == nil {
		ps.Tasks = make(map[string]*TaskRecord)
	}
	if ps.Idempotency == nil {
		ps.Idempotency = make(map[string]string)
	}

	s.mu.Lock()
	s.tasks = ps.Tasks
	s.idempotency = ps.Idempotency
	s.mu.Unlock()
	return s.Save()
}

func writeJSONAtomic(destPath string, raw []byte) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create store dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".store-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("atomic rename store file: %w", err)
	}
	return nil
}

// AdmitRequest performs principal-scoped idempotent task admission and prevents
// silent cross-route failover while another attempt in the same context or key
// is active or unreconciled.
func (s *Store) AdmitRequest(principalID string, req contracts.DelegationRequest, route contracts.Route) (*TaskRecord, bool, error) {
	if principalID == "" {
		return nil, false, errors.New("principalId is required")
	}
	if !route.IsValid() {
		return nil, false, fmt.Errorf("invalid route %q", route)
	}
	if err := contracts.ValidateRequest(req); err != nil {
		return nil, false, err
	}
	hash, err := contracts.ComputePayloadHash(req)
	if err != nil {
		return nil, false, err
	}

	idempKey := principalID + ":" + req.RequestID

	s.mu.Lock()
	if existingID, ok := s.idempotency[idempKey]; ok {
		rec := s.tasks[existingID]
		if rec == nil {
			s.mu.Unlock()
			return nil, false, fmt.Errorf("corrupt idempotency index for %s", existingID)
		}
		if rec.PayloadHash != hash {
			s.mu.Unlock()
			return nil, false, ErrPayloadMismatch
		}
		if rec.Route != route {
			s.mu.Unlock()
			return nil, false, ErrRouteConflict
		}
		cloned := cloneTaskRecord(rec)
		s.mu.Unlock()
		return cloned, true, nil
	}

	// Guard against silent cross-route retry for the same context while an attempt
	// on another route is still active or unknown/unreconciled.
	contextID := req.ContextID
	if contextID != "" {
		for _, t := range s.tasks {
			if t.PrincipalID == principalID && t.ContextID == contextID && !t.Status.IsTerminal() && t.Route != route {
				s.mu.Unlock()
				return nil, false, ErrRouteConflict
			}
		}
	} else {
		contextID = "ctx-" + newID()
	}

	now := time.Now().UTC()
	taskID := "task-" + newID()
	attemptID := "att-" + newID()

	rec := &TaskRecord{
		TaskID:           taskID,
		ContextID:        contextID,
		PrincipalID:      principalID,
		RequestID:        req.RequestID,
		PayloadHash:      hash,
		Route:            route,
		CurrentAttemptID: attemptID,
		Request:          req,
		Status:           contracts.StatusPending,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	s.tasks[taskID] = rec
	s.idempotency[idempKey] = taskID
	cloned := cloneTaskRecord(rec)
	s.mu.Unlock()

	if err := s.Save(); err != nil {
		return nil, false, err
	}
	return cloned, false, nil
}

// GetTask returns a copy of the task record if principalID owns it.
// Matches either local TaskID or manifest.Identity.A2ATaskID.
func (s *Store) GetTask(principalID, taskID string) (*TaskRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		return nil, ErrNotFound
	}
	if principalID != "" && rec.PrincipalID != principalID {
		return nil, ErrUnauthorized
	}
	return cloneTaskRecord(rec), nil
}

func (s *Store) findTaskLocked(taskID string) (*TaskRecord, bool) {
	if rec, ok := s.tasks[taskID]; ok {
		return rec, true
	}
	for _, rec := range s.tasks {
		if rec.Manifest != nil && rec.Manifest.Identity.A2ATaskID == taskID {
			return rec, true
		}
	}
	return nil, false
}

// MarkWorking transitions a non-terminal active attempt to working and records the AGY session ID.
func (s *Store) MarkWorking(taskID, attemptID, agySessionID string) error {
	s.mu.Lock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if rec.Status.IsTerminal() {
		s.mu.Unlock()
		return ErrTaskTerminal
	}
	if rec.CurrentAttemptID != attemptID {
		s.mu.Unlock()
		return ErrStaleAttempt
	}
	rec.Status = contracts.StatusWorking
	if agySessionID != "" {
		rec.AGYSessionID = agySessionID
	}
	rec.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()
	return s.Save()
}

// CompleteAttempt writes the authoritative ResultManifest only if the task is non-terminal
// and attemptID matches the current active attempt.
func (s *Store) CompleteAttempt(taskID, attemptID string, manifest contracts.ResultManifest) error {
	s.mu.Lock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if rec.Status.IsTerminal() {
		s.mu.Unlock()
		return ErrTaskTerminal
	}
	if rec.CurrentAttemptID != attemptID {
		s.mu.Unlock()
		return ErrStaleAttempt
	}
	if manifest.SchemaVersion == "" {
		manifest.SchemaVersion = contracts.ResultSchemaVersion
	}
	if manifest.AcceptanceStatus == "" {
		manifest.AcceptanceStatus = contracts.AcceptancePending
	}
	if manifest.CreatedAt.IsZero() {
		manifest.CreatedAt = time.Now().UTC()
	}

	mCopy := manifest
	rec.Status = manifest.ExecutionStatus
	if manifest.Identity.AGYSessionID != "" {
		rec.AGYSessionID = manifest.Identity.AGYSessionID
	}
	rec.Manifest = &mCopy
	rec.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()
	return s.Save()
}

// ReconcileUnknown explicitly transitions a StatusUnknown task to a terminal status.
func (s *Store) ReconcileUnknown(principalID, taskID string, status contracts.ExecutionStatus, note string) (*TaskRecord, error) {
	if !status.IsTerminal() {
		return nil, fmt.Errorf("reconcile requires terminal status, got %q", status)
	}
	s.mu.Lock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if principalID != "" && rec.PrincipalID != principalID {
		s.mu.Unlock()
		return nil, ErrUnauthorized
	}
	if rec.Status != contracts.StatusUnknown {
		s.mu.Unlock()
		return nil, fmt.Errorf("task %s is %s, not unknown", taskID, rec.Status)
	}
	rec.Status = status
	if rec.Manifest != nil {
		rec.Manifest.ExecutionStatus = status
		if note != "" {
			rec.Manifest.Summary = note
		}
	}
	rec.UpdatedAt = time.Now().UTC()
	cloned := cloneTaskRecord(rec)
	s.mu.Unlock()
	if err := s.Save(); err != nil {
		return nil, err
	}
	return cloned, nil
}

// RecordQuestion appends a sequence-numbered approval question for the active attempt
// and sets the task status to input-required.
func (s *Store) RecordQuestion(taskID, attemptID, prompt, toolKind string, options []string) (contracts.ApprovalQuestion, error) {
	s.mu.Lock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		s.mu.Unlock()
		return contracts.ApprovalQuestion{}, ErrNotFound
	}
	if rec.Status.IsTerminal() {
		s.mu.Unlock()
		return contracts.ApprovalQuestion{}, ErrTaskTerminal
	}
	if rec.CurrentAttemptID != attemptID {
		s.mu.Unlock()
		return contracts.ApprovalQuestion{}, ErrStaleAttempt
	}

	rec.NextQuestionSeq++
	optsCopy := make([]string, len(options))
	copy(optsCopy, options)
	q := contracts.ApprovalQuestion{
		TaskID:     taskID,
		AttemptID:  attemptID,
		QuestionID: "q-" + newID(),
		Sequence:   rec.NextQuestionSeq,
		Prompt:     prompt,
		ToolKind:   toolKind,
		Options:    optsCopy,
		CreatedAt:  time.Now().UTC(),
		Answered:   false,
	}
	rec.Questions = append(rec.Questions, q)
	rec.Status = contracts.StatusInputRequired
	rec.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()

	if err := s.Save(); err != nil {
		return contracts.ApprovalQuestion{}, err
	}
	return q, nil
}

// AnswerQuestion validates that ans matches the exact pending question ID, attempt ID,
// and sequence number, blocking replay attacks.
func (s *Store) AnswerQuestion(ans contracts.ApprovalAnswer) error {
	s.mu.Lock()
	rec, ok := s.tasks[ans.TaskID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if rec.Status.IsTerminal() {
		s.mu.Unlock()
		return ErrTaskTerminal
	}
	if rec.CurrentAttemptID != ans.AttemptID {
		s.mu.Unlock()
		return ErrStaleAttempt
	}

	matchedIdx := -1
	for i := range rec.Questions {
		q := rec.Questions[i]
		if q.QuestionID == ans.QuestionID && q.Sequence == ans.Sequence && !q.Answered {
			matchedIdx = i
			break
		}
	}
	if matchedIdx == -1 {
		s.mu.Unlock()
		return ErrApprovalReplay
	}

	rec.Questions[matchedIdx].Answered = true
	rec.Status = contracts.StatusWorking
	rec.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()
	return s.Save()
}

// TaskFilter selects tasks returned by Store.ListTasks. Empty fields match all records.
type TaskFilter struct {
	PrincipalID string
	Status      contracts.ExecutionStatus
	Acceptance  contracts.AcceptanceStatus
	WorkspaceID string
	WorkerID    string
	Limit       int
}

// ListTasks returns cloned task records matching filter, ordered newest-updated first.
func (s *Store) ListTasks(filter TaskFilter) []*TaskRecord {
	s.mu.RLock()
	out := make([]*TaskRecord, 0, len(s.tasks))
	for _, rec := range s.tasks {
		if !matchesFilter(rec, filter) {
			continue
		}
		out = append(out, cloneTaskRecord(rec))
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].TaskID < out[j].TaskID
	})

	if filter.Limit > 0 && len(out) > filter.Limit {
		return out[:filter.Limit]
	}
	return out
}

func matchesFilter(rec *TaskRecord, f TaskFilter) bool {
	if f.PrincipalID != "" && rec.PrincipalID != f.PrincipalID {
		return false
	}
	if f.Status != "" && rec.Status != f.Status {
		return false
	}
	if f.WorkspaceID != "" && !strings.EqualFold(rec.Request.Workspace.ID, f.WorkspaceID) {
		return false
	}
	if f.WorkerID != "" {
		wID := rec.Request.WorkerID
		if rec.Manifest != nil && rec.Manifest.Identity.WorkerID != "" {
			wID = rec.Manifest.Identity.WorkerID
		}
		if !strings.EqualFold(wID, f.WorkerID) {
			return false
		}
	}
	if f.Acceptance != "" {
		acc := contracts.AcceptancePending
		if rec.Manifest != nil && rec.Manifest.AcceptanceStatus != "" {
			acc = rec.Manifest.AcceptanceStatus
		}
		if acc != f.Acceptance {
			return false
		}
	}
	return true
}

// SetAcceptance lets the lead harness record acceptance independently of execution/validation.
func (s *Store) SetAcceptance(principalID, taskID string, acc contracts.AcceptanceStatus) (*TaskRecord, error) {
	if !acc.IsValid() {
		return nil, fmt.Errorf("invalid acceptanceStatus %q", acc)
	}
	s.mu.Lock()
	rec, ok := s.findTaskLocked(taskID)
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if principalID != "" && rec.PrincipalID != principalID {
		s.mu.Unlock()
		return nil, ErrUnauthorized
	}
	if rec.Manifest == nil {
		s.mu.Unlock()
		return nil, errors.New("cannot set acceptance before manifest exists")
	}
	rec.Manifest.AcceptanceStatus = acc
	rec.UpdatedAt = time.Now().UTC()
	cloned := cloneTaskRecord(rec)
	s.mu.Unlock()
	if err := s.Save(); err != nil {
		return nil, err
	}
	return cloned, nil
}

func cloneTaskRecord(src *TaskRecord) *TaskRecord {
	if src == nil {
		return nil
	}
	cp := *src
	if len(src.Questions) > 0 {
		cp.Questions = make([]contracts.ApprovalQuestion, len(src.Questions))
		for i, q := range src.Questions {
			cp.Questions[i] = q
			if len(q.Options) > 0 {
				opts := make([]string, len(q.Options))
				copy(opts, q.Options)
				cp.Questions[i].Options = opts
			}
		}
	}
	if src.Manifest != nil {
		m := *src.Manifest
		if src.Manifest.ChangePackage != nil {
			chg := *src.Manifest.ChangePackage
			if len(chg.Files) > 0 {
				files := make([]contracts.FileChange, len(chg.Files))
				copy(files, chg.Files)
				chg.Files = files
			}
			m.ChangePackage = &chg
		}
		if src.Manifest.ValidationReport != nil {
			vr := *src.Manifest.ValidationReport
			if len(vr.Checks) > 0 {
				checks := make([]contracts.CheckResult, len(vr.Checks))
				copy(checks, vr.Checks)
				vr.Checks = checks
			}
			if len(vr.ChecksNotRun) > 0 {
				notRun := make([]string, len(vr.ChecksNotRun))
				copy(notRun, vr.ChecksNotRun)
				vr.ChecksNotRun = notRun
			}
			m.ValidationReport = &vr
		}
		cp.Manifest = &m
	}
	return &cp
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
