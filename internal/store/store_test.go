package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

func sampleReq(reqID, ctxID string) contracts.DelegationRequest {
	return contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         reqID,
		ContextID:         ctxID,
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo-a", BaseCommit: "0fc17dc"},
		Instructions:      "Review module boundaries",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}
}

func TestAdmitRequestIdempotencyAndConflicts(t *testing.T) {
	t.Parallel()

	s, err := New("")
	if err != nil {
		t.Fatalf("New store failed: %v", err)
	}

	// Missing principal / invalid route fail
	if _, _, err := s.AdmitRequest("", sampleReq("r", ""), contracts.RouteACP); err == nil {
		t.Fatalf("expected error on empty principal")
	}
	if _, _, err := s.AdmitRequest("alice", sampleReq("r", ""), contracts.Route("bad")); err == nil {
		t.Fatalf("expected error on invalid route")
	}

	req := sampleReq("req-1", "ctx-1")
	t1, deduped, err := s.AdmitRequest("alice", req, contracts.RouteACP)
	if err != nil {
		t.Fatalf("AdmitRequest failed: %v", err)
	}
	if deduped {
		t.Fatalf("expected first admission not to be deduped")
	}

	// Identical retry returns existing task
	t2, deduped, err := s.AdmitRequest("alice", req, contracts.RouteACP)
	if err != nil {
		t.Fatalf("retry AdmitRequest failed: %v", err)
	}
	if !deduped || t2.TaskID != t1.TaskID {
		t.Fatalf("expected deduped task %s, got deduped=%v task=%s", t1.TaskID, deduped, t2.TaskID)
	}

	// Same requestId on alternate route fails with ErrRouteConflict
	if _, _, err := s.AdmitRequest("alice", req, contracts.RouteA2A); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("expected ErrRouteConflict when switching route on same requestId, got %v", err)
	}

	// Different principal with same requestId is scoped separately
	tOther, deduped, err := s.AdmitRequest("bob", req, contracts.RouteACP)
	if err != nil || deduped || tOther.TaskID == t1.TaskID {
		t.Fatalf("expected separate principal scope for bob")
	}

	// Same principal + requestId with modified payload is rejected
	modified := req
	modified.Instructions = "Mutate everything"
	if _, _, err := s.AdmitRequest("alice", modified, contracts.RouteACP); !errors.Is(err, ErrPayloadMismatch) {
		t.Fatalf("expected ErrPayloadMismatch, got %v", err)
	}

	// Same principal + active context on alternate route is blocked (no silent cross-route retry)
	reqOtherRoute := sampleReq("req-2", "ctx-1")
	if _, _, err := s.AdmitRequest("alice", reqOtherRoute, contracts.RouteA2A); !errors.Is(err, ErrRouteConflict) {
		t.Fatalf("expected ErrRouteConflict on active alternate route, got %v", err)
	}
}

func TestMarkWorkingStaleAttemptTerminalAndAcceptance(t *testing.T) {
	t.Parallel()

	s, _ := New("")
	// Auto-generated contextId when omitted
	rec, _, err := s.AdmitRequest("alice", sampleReq("req-1", ""), contracts.RouteACP)
	if err != nil || rec.ContextID == "" {
		t.Fatalf("AdmitRequest failed: rec=%+v err=%v", rec, err)
	}

	if err := s.MarkWorking("missing", rec.CurrentAttemptID, "sess"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := s.MarkWorking(rec.TaskID, "att-wrong", "sess"); !errors.Is(err, ErrStaleAttempt) {
		t.Fatalf("expected ErrStaleAttempt, got %v", err)
	}
	if err := s.MarkWorking(rec.TaskID, rec.CurrentAttemptID, "agy-sess-1"); err != nil {
		t.Fatalf("MarkWorking failed: %v", err)
	}
	if _, err := s.SetAcceptance("alice", rec.TaskID, contracts.AcceptanceAccepted); err == nil {
		t.Fatalf("expected SetAcceptance before manifest to fail")
	}

	// Wrong attemptId rejected
	err = s.CompleteAttempt(rec.TaskID, "att-wrong", contracts.ResultManifest{
		ExecutionStatus:  contracts.StatusCompleted,
		ValidationStatus: contracts.ValidationNotRun,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "late completion",
	})
	if !errors.Is(err, ErrStaleAttempt) {
		t.Fatalf("expected ErrStaleAttempt, got %v", err)
	}

	// Correct attempt succeeds
	err = s.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, contracts.ResultManifest{
		Identity: contracts.IdentityRecord{
			PrincipalID:  rec.PrincipalID,
			RequestID:    rec.RequestID,
			AttemptID:    rec.CurrentAttemptID,
			Route:        rec.Route,
			WorkspaceID:  "repo-a",
			AGYSessionID: "agy-sess-1",
			A2ATaskID:    "remote-a2a-task-77",
		},
		ExecutionStatus:  contracts.StatusCompleted,
		ValidationStatus: contracts.ValidationPassed,
		Summary:          "done",
		ChangePackage: &contracts.ChangePackage{
			BaseCommit: "0fc17dc",
			Files:      []contracts.FileChange{{Path: "a.go", Action: "added"}},
		},
		ValidationReport: &contracts.ValidationReport{
			Profile:      "go-test",
			Checks:       []contracts.CheckResult{{Name: "go-test", Passed: true}},
			ChecksNotRun: []string{"git-diff-check"},
		},
	})
	if err != nil {
		t.Fatalf("CompleteAttempt failed: %v", err)
	}

	// Independent lead acceptance update (also verifying lookup by remote A2ATaskID)
	byRemote, err := s.GetTask("alice", "remote-a2a-task-77")
	if err != nil || byRemote.TaskID != rec.TaskID {
		t.Fatalf("expected GetTask by remote A2ATaskID to resolve %s, got %+v err=%v", rec.TaskID, byRemote, err)
	}
	accRec, err := s.SetAcceptance("alice", "remote-a2a-task-77", contracts.AcceptanceAccepted)
	if err != nil || accRec.Manifest.AcceptanceStatus != contracts.AcceptanceAccepted {
		t.Fatalf("SetAcceptance failed: %+v err=%v", accRec, err)
	}
	if _, err := s.SetAcceptance("mallory", rec.TaskID, contracts.AcceptanceRejected); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for mallory SetAcceptance, got %v", err)
	}

	// Further completions and MarkWorking on terminal task fail
	if err := s.MarkWorking(rec.TaskID, rec.CurrentAttemptID, "s"); !errors.Is(err, ErrTaskTerminal) {
		t.Fatalf("expected ErrTaskTerminal on MarkWorking, got %v", err)
	}
	err = s.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, contracts.ResultManifest{
		ExecutionStatus: contracts.StatusFailed,
		Summary:         "overwrite attempt",
	})
	if !errors.Is(err, ErrTaskTerminal) {
		t.Fatalf("expected ErrTaskTerminal, got %v", err)
	}
}

func TestApprovalSequenceReplayPrevention(t *testing.T) {
	t.Parallel()

	s, _ := New("")
	rec, _, err := s.AdmitRequest("alice", sampleReq("req-1", "ctx-1"), contracts.RouteACP)
	if err != nil {
		t.Fatalf("AdmitRequest failed: %v", err)
	}

	q1, err := s.RecordQuestion(rec.TaskID, rec.CurrentAttemptID, "Allow read?", "read", []string{"allow_once", "reject_once"})
	if err != nil {
		t.Fatalf("RecordQuestion q1 failed: %v", err)
	}
	if q1.Sequence != 1 {
		t.Fatalf("expected sequence 1, got %d", q1.Sequence)
	}

	ans1 := contracts.ApprovalAnswer{
		TaskID:     rec.TaskID,
		AttemptID:  rec.CurrentAttemptID,
		QuestionID: q1.QuestionID,
		Sequence:   1,
		OptionID:   "allow_once",
		Approved:   true,
	}
	if err := s.AnswerQuestion(ans1); err != nil {
		t.Fatalf("AnswerQuestion q1 failed: %v", err)
	}

	// Replaying the same answer fails
	if err := s.AnswerQuestion(ans1); !errors.Is(err, ErrApprovalReplay) {
		t.Fatalf("expected ErrApprovalReplay on replay, got %v", err)
	}

	// Second question gets sequence 2; replaying seq 1 for q2 fails
	q2, err := s.RecordQuestion(rec.TaskID, rec.CurrentAttemptID, "Allow write?", "edit", []string{"allow_once", "reject_once"})
	if err != nil || q2.Sequence != 2 {
		t.Fatalf("RecordQuestion q2 failed: seq=%d err=%v", q2.Sequence, err)
	}
	replayForQ2 := contracts.ApprovalAnswer{
		TaskID:     rec.TaskID,
		AttemptID:  rec.CurrentAttemptID,
		QuestionID: q2.QuestionID,
		Sequence:   1, // stale sequence!
		OptionID:   "allow_once",
		Approved:   true,
	}
	if err := s.AnswerQuestion(replayForQ2); !errors.Is(err, ErrApprovalReplay) {
		t.Fatalf("expected ErrApprovalReplay for wrong sequence, got %v", err)
	}
	if err := s.AnswerQuestion(contracts.ApprovalAnswer{TaskID: rec.TaskID, AttemptID: "wrong-att"}); !errors.Is(err, ErrStaleAttempt) {
		t.Fatalf("expected ErrStaleAttempt on AnswerQuestion, got %v", err)
	}
}

func TestPersistenceAndReconcileUnknown(t *testing.T) {
	t.Parallel()

	stateFile := filepath.Join(t.TempDir(), "state", "harness.json")
	s1, err := New(stateFile)
	if err != nil {
		t.Fatalf("New store failed: %v", err)
	}

	rec, _, err := s1.AdmitRequest("alice", sampleReq("req-9", "ctx-9"), contracts.RouteACP)
	if err != nil {
		t.Fatalf("AdmitRequest failed: %v", err)
	}
	if err := s1.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, contracts.ResultManifest{
		ExecutionStatus:  contracts.StatusUnknown,
		ValidationStatus: contracts.ValidationNotRun,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "transport lost",
	}); err != nil {
		t.Fatalf("CompleteAttempt StatusUnknown failed: %v", err)
	}

	// Reload from disk in fresh Store instance
	s2, err := New(stateFile)
	if err != nil {
		t.Fatalf("Reload Store failed: %v", err)
	}
	loaded, err := s2.GetTask("alice", rec.TaskID)
	if err != nil {
		t.Fatalf("GetTask failed: %v", err)
	}
	if loaded.Status != contracts.StatusUnknown {
		t.Fatalf("expected StatusUnknown after reload, got %s", loaded.Status)
	}

	if _, err := s2.GetTask("alice", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := s2.GetTask("mallory", rec.TaskID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for mallory, got %v", err)
	}

	if _, err := s2.ReconcileUnknown("alice", rec.TaskID, contracts.StatusWorking, ""); err == nil {
		t.Fatalf("expected non-terminal status reconcile to fail")
	}
	if _, err := s2.ReconcileUnknown("mallory", rec.TaskID, contracts.StatusCancelled, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on reconcile, got %v", err)
	}

	// Reconcile unknown to cancelled
	reconciled, err := s2.ReconcileUnknown("alice", rec.TaskID, contracts.StatusCancelled, "verified stopped")
	if err != nil {
		t.Fatalf("ReconcileUnknown failed: %v", err)
	}
	if reconciled.Status != contracts.StatusCancelled {
		t.Fatalf("expected StatusCancelled, got %s", reconciled.Status)
	}

	// Corrupt JSON file fails Load cleanly
	badFile := filepath.Join(t.TempDir(), "corrupt.json")
	_ = os.WriteFile(badFile, []byte("{bad json"), 0o644)
	if _, err := New(badFile); err == nil {
		t.Fatalf("expected error loading corrupt JSON state file")
	}

	// Snapshot and rollback verification
	snapFile := filepath.Join(t.TempDir(), "backup", "snap.json")
	if err := s2.CreateSnapshot(snapFile); err != nil {
		t.Fatalf("CreateSnapshot failed: %v", err)
	}
	// Mutate s2 after snapshot
	extra, _, err := s2.AdmitRequest("alice", sampleReq("req-post-snap", "ctx-post"), contracts.RouteACP)
	if err != nil {
		t.Fatalf("AdmitRequest after snapshot failed: %v", err)
	}
	// Restore snapshot rolls back extra task
	if err := s2.RestoreSnapshot(snapFile); err != nil {
		t.Fatalf("RestoreSnapshot failed: %v", err)
	}
	if _, err := s2.GetTask("alice", extra.TaskID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected post-snapshot task %s to be rolled back, got err=%v", extra.TaskID, err)
	}
	if _, err := s2.GetTask("alice", rec.TaskID); err != nil {
		t.Fatalf("expected pre-snapshot task %s preserved after restore, got err=%v", rec.TaskID, err)
	}
}

func TestListTasksFiltersAndInvalidAcceptance(t *testing.T) {
	t.Parallel()

	s, _ := New("")
	req1 := sampleReq("req-list-1", "ctx-l1")
	req1.WorkerID = "agy"
	t1, _, _ := s.AdmitRequest("alice", req1, contracts.RouteACP)
	_ = s.CompleteAttempt(t1.TaskID, t1.CurrentAttemptID, contracts.ResultManifest{
		Identity:         contracts.IdentityRecord{PrincipalID: "alice", RequestID: req1.RequestID, AttemptID: t1.CurrentAttemptID, Route: contracts.RouteACP, WorkerID: "agy", WorkspaceID: "repo-a", A2ATaskID: t1.TaskID},
		ExecutionStatus:  contracts.StatusCompleted,
		ValidationStatus: contracts.ValidationPassed,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "done 1",
	})

	req2 := sampleReq("req-list-2", "ctx-l2")
	req2.WorkerID = "opencode"
	req2.Workspace.ID = "repo-b"
	t2, _, _ := s.AdmitRequest("bob", req2, contracts.RouteA2A)
	_ = s.CompleteAttempt(t2.TaskID, t2.CurrentAttemptID, contracts.ResultManifest{
		Identity:         contracts.IdentityRecord{PrincipalID: "bob", RequestID: req2.RequestID, AttemptID: t2.CurrentAttemptID, Route: contracts.RouteA2A, WorkerID: "opencode", WorkspaceID: "repo-b", A2ATaskID: t2.TaskID},
		ExecutionStatus:  contracts.StatusUnknown,
		ValidationStatus: contracts.ValidationNotRun,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "lost connection",
	})

	if _, err := s.SetAcceptance("alice", t1.TaskID, contracts.AcceptanceStatus("bogus")); err == nil {
		t.Fatalf("expected invalid acceptanceStatus error")
	}
	if _, err := s.SetAcceptance("alice", t1.TaskID, contracts.AcceptanceRejected); err != nil {
		t.Fatalf("SetAcceptance rejected failed: %v", err)
	}

	if got := s.ListTasks(TaskFilter{}); len(got) != 2 {
		t.Fatalf("expected 2 total tasks, got %d", len(got))
	}
	if got := s.ListTasks(TaskFilter{Status: contracts.StatusUnknown}); len(got) != 1 || got[0].TaskID != t2.TaskID {
		t.Fatalf("expected 1 unknown task %s, got %+v", t2.TaskID, got)
	}
	if got := s.ListTasks(TaskFilter{Acceptance: contracts.AcceptanceRejected}); len(got) != 1 || got[0].TaskID != t1.TaskID {
		t.Fatalf("expected 1 rejected task %s, got %+v", t1.TaskID, got)
	}
	if got := s.ListTasks(TaskFilter{WorkerID: "opencode", WorkspaceID: "repo-b"}); len(got) != 1 || got[0].TaskID != t2.TaskID {
		t.Fatalf("expected worker/workspace match for %s, got %+v", t2.TaskID, got)
	}
	if got := s.ListTasks(TaskFilter{Limit: 1}); len(got) != 1 {
		t.Fatalf("expected limit 1, got %d", len(got))
	}
}
