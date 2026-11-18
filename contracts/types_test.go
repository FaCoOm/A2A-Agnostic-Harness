package contracts

import "testing"

func validSampleRequest() DelegationRequest {
	return DelegationRequest{
		SchemaVersion: RequestSchemaVersion,
		RequestID:     "req-001",
		ContextID:     "ctx-001",
		Operation:     OpReview,
		Workspace: WorkspaceSpec{
			ID:         "a2a-agnostic-harness",
			BaseCommit: "0fc17dc",
		},
		Instructions:      "Review repository architecture.",
		Context:           ContextSpec{Files: []string{"docs/architecture-development-plan.md"}},
		Model:             "gemini-3.8-flash",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
		Deliverables:      []string{"summary", "result-manifest"},
	}
}

func TestValidateRequest(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid request", func(t *testing.T) {
		if err := ValidateRequest(validSampleRequest()); err != nil {
			t.Fatalf("expected valid request, got error: %v", err)
		}
		ocReq := validSampleRequest()
		ocReq.WorkerID = "opencode"
		ocReq.Model = "omniroute/openrouter/deepseek/deepseek-v4.1-flash:free"
		ocReq.DelegationDepth = 1
		ocReq.TargetDestination = "http://127.0.0.1:8080"
		if err := ValidateRequest(ocReq); err != nil {
			t.Fatalf("expected valid opencode model/worker request, got: %v", err)
		}
	})

	cases := []struct {
		name   string
		mutate func(*DelegationRequest)
	}{
		{
			name:   "wrong schemaVersion",
			mutate: func(r *DelegationRequest) { r.SchemaVersion = "v0" },
		},
		{
			name:   "invalid requestId",
			mutate: func(r *DelegationRequest) { r.RequestID = "req/../../bad" },
		},
		{
			name:   "invalid operation",
			mutate: func(r *DelegationRequest) { r.Operation = "exec-shell" },
		},
		{
			name:   "workspace traversal",
			mutate: func(r *DelegationRequest) { r.Workspace.ID = "repo..evil" },
		},
		{
			name:   "invalid baseCommit",
			mutate: func(r *DelegationRequest) { r.Workspace.BaseCommit = "not-a-sha!" },
		},
		{
			name:   "empty instructions",
			mutate: func(r *DelegationRequest) { r.Instructions = "   " },
		},
		{
			name:   "unknown policyProfile",
			mutate: func(r *DelegationRequest) { r.PolicyProfile = "root-all" },
		},
		{
			name:   "unknown validationProfile",
			mutate: func(r *DelegationRequest) { r.ValidationProfile = "rm-rf" },
		},
		{
			name: "implement under read-only policy rejected",
			mutate: func(r *DelegationRequest) {
				r.Operation = OpImplement
				r.PolicyProfile = "read-only-review"
			},
		},
		{
			name:   "context file path traversal rejected",
			mutate: func(r *DelegationRequest) { r.Context.Files = []string{"../secrets.txt"} },
		},
		{
			name:   "context file windows drive path rejected",
			mutate: func(r *DelegationRequest) { r.Context.Files = []string{`C:\Windows\System32\drivers\etc\hosts`} },
		},
		{
			name:   "unsupported deliverable rejected",
			mutate: func(r *DelegationRequest) { r.Deliverables = []string{"arbitrary-binary"} },
		},
		{
			name:   "invalid model identifier",
			mutate: func(r *DelegationRequest) { r.Model = "model;rm -rf" },
		},
		{
			name:   "invalid workerId",
			mutate: func(r *DelegationRequest) { r.WorkerID = "bad/worker" },
		},
		{
			name:   "negative delegationDepth",
			mutate: func(r *DelegationRequest) { r.DelegationDepth = -1 },
		},
		{
			name:   "invalid resumeSessionId",
			mutate: func(r *DelegationRequest) { r.ResumeSessionID = "../bad-session" },
		},
		{
			name:   "invalid retentionPolicy",
			mutate: func(r *DelegationRequest) { r.RetentionPolicy = "never-delete" },
		},
		{
			name:   "negative maxOutputBytes",
			mutate: func(r *DelegationRequest) { r.MaxOutputBytes = -1 },
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := validSampleRequest()
			tc.mutate(&req)
			if err := ValidateRequest(req); err == nil {
				t.Fatalf("expected validation error for case %q, got nil", tc.name)
			}
		})
	}
}

func TestComputePayloadHashDeterministic(t *testing.T) {
	t.Parallel()

	req1 := validSampleRequest()
	req2 := validSampleRequest()
	req2.Instructions = "  " + req2.Instructions + "  "

	h1, err := ComputePayloadHash(req1)
	if err != nil {
		t.Fatalf("ComputePayloadHash failed: %v", err)
	}
	h2, err := ComputePayloadHash(req2)
	if err != nil {
		t.Fatalf("ComputePayloadHash failed: %v", err)
	}
	if h1 != h2 {
		t.Fatalf("expected canonical hashes to match, got %s vs %s", h1, h2)
	}

	req3 := validSampleRequest()
	req3.Instructions = "Different instructions"
	h3, err := ComputePayloadHash(req3)
	if err != nil {
		t.Fatalf("ComputePayloadHash failed: %v", err)
	}
	if h1 == h3 {
		t.Fatalf("expected distinct hashes for distinct instructions")
	}
}

func TestStatusAndRouteMethods(t *testing.T) {
	t.Parallel()

	if !RouteACP.IsValid() || !RouteA2A.IsValid() || Route("grpc").IsValid() {
		t.Fatalf("unexpected route validity check result")
	}

	if !StatusCompleted.IsTerminal() || !StatusFailed.IsTerminal() || !StatusCancelled.IsTerminal() {
		t.Fatalf("expected completed/failed/cancelled to be terminal")
	}
	if StatusPending.IsTerminal() || StatusWorking.IsTerminal() || StatusInputRequired.IsTerminal() || StatusUnknown.IsTerminal() {
		t.Fatalf("expected pending/working/input-required/unknown to be non-terminal")
	}

	if !RetentionAlwaysClean.IsValid() || !RetentionKeepOnFailure.IsValid() || !RetentionKeepUntilAccepted.IsValid() || RetentionPolicy("invalid").IsValid() {
		t.Fatalf("unexpected retention policy validity check result")
	}
	if !AcceptancePending.IsValid() || !AcceptanceAccepted.IsValid() || !AcceptanceRejected.IsValid() || AcceptanceStatus("approved").IsValid() {
		t.Fatalf("unexpected acceptance status validity check result")
	}

	m := ResultManifest{
		SchemaVersion: ResultSchemaVersion,
		Identity: IdentityRecord{
			PrincipalID: "alice",
			RequestID:   "req-1",
			AttemptID:   "att-1",
			Route:       RouteACP,
			WorkerID:    "opencode",
			WorkspaceID: "repo",
			A2ATaskID:   "task-1",
		},
		ExecutionStatus:  StatusCompleted,
		ValidationStatus: ValidationPassed,
		AcceptanceStatus: AcceptancePending,
		DurationMs:       42,
	}
	corr := m.Correlation()
	if corr.WorkerID != "opencode" || corr.DurationMs != 42 || corr.A2ATaskID != "task-1" {
		t.Fatalf("unexpected CorrelationRecord: %+v", corr)
	}
}
