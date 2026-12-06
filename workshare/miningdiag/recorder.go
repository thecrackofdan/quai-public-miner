// Package miningdiag emits lossy, bounded observations, never mining authority.
package miningdiag

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dominant-strategies/go-quai/common"
)

const QueueCapacity = 256
const RateLimit = 128 // Per recorder, per UTC second; no per-peer maps.
const MaxRecordBytes = 4096

type Kind uint8

const (
	UnknownKind Kind = iota
	ContextStore
	TransitionBegin
	TransitionEnd
	ProviderRequest
	ProviderSnapshot
	ClientAuthorization
	ClientRevocation
	ClientRegistration
	ClientSubmission
	ClientWrite
	ClientHeadObservation
	ClientEnqueue
	ClientGuard
	ClientJobQueued
	ClientJobDispatch
	ClientNotifyStart
	ClientNotifyDone
	ClientShareReceived
	ClientShareResult
	ClientRegistrationQueued
	ClientRegistrationStart
	ClientRegistrationReady
	ClientJobReady
	ClientJobSkipped
	ClientHeadHint
	ClientRefreshStart
	ClientRefreshDone
	ClientHeadSettling
	ClientEvidenceExchange
	ProviderSelectedHeadReply
	ClientCheckpointRecovery
)

var kindNames = [...]string{"unknown", "context_store", "transition_begin", "transition_end", "provider_request", "provider_snapshot", "client_authorization", "client_revocation", "client_registration", "client_submission", "client_write", "client_head_observation", "client_enqueue", "client_guard", "client_job_queued", "client_job_dispatch", "client_notify_start", "client_notify_done", "client_share_received", "client_share_result", "client_registration_queued", "client_registration_start", "client_registration_ready", "client_job_ready", "client_job_skipped", "client_head_hint", "client_refresh_start", "client_refresh_done", "client_head_settling", "client_evidence_exchange", "provider_selected_head_reply", "client_checkpoint_recovery"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "unknown"
}
func (k Kind) MarshalJSON() ([]byte, error) { return json.Marshal(k.String()) }

type Predicate uint8

const (
	UnknownPredicate Predicate = iota
	Success
	Disabled
	PeerUnauthorized
	RequestShape
	AlgorithmUnsupported
	PayoutMissing
	PayoutInvalid
	SlotsFull
	RequestCanceled
	ReplayDuplicate
	ReplayBudget
	SnapshotUnavailable
	SnapshotNotReady
	SnapshotGenerationZero
	GenesisMismatch
	ParentMismatch
	HeightMismatch
	RegistrationLifetime
	PendingDecode
	PendingMismatch
	FrozenUnsupported
	PreparationFailed
	PreparedMismatch
	PreparedBinding
	PreparedEncode
	BodyEncode
	BodyBudget
	RegistrationExpired
	ConfirmationUnavailable
	ConfirmationChanged
	TokenEntropy
	RegistrationBudget
	SubmitShape
	TokenMissing
	TokenPeerMismatch
	ClientGenerationMismatch
	ServerGenerationMismatch
	ContextMismatch
	RegisteredParentMismatch
	RegisteredHeightMismatch
	RegisteredAlgorithmMismatch
	RegisteredPayoutMismatch
	TokenExpired
	DeadlineMismatch
	CandidateDecode
	CandidateBinding
	CandidateFreshness
	ProofRejected
	ProofDuplicate
	ProofBudget
	ProcessingUnknown
	ProcessingFailed
	ProcessingIncomplete
	RecoveredPanic
	BackendMissing
	HeadUnavailable
	StateUnavailable
	PendingHeadMismatch
	ContextRevoked
	LocalFailure
	CandidateEncode
	SubmissionBudget
	SubmissionQueueFull
	RequestEntropy
	MissingHandoff
)

var predicateNames = [...]string{"unknown", "success", "disabled", "peer_unauthorized", "request_shape", "algorithm_unsupported", "payout_missing", "payout_invalid", "slots_full", "request_canceled", "replay_duplicate", "replay_budget", "snapshot_unavailable", "snapshot_not_ready", "snapshot_generation_zero", "genesis_mismatch", "parent_mismatch", "height_mismatch", "registration_lifetime", "pending_decode", "pending_mismatch", "frozen_unsupported", "preparation_failed", "prepared_mismatch", "prepared_binding", "prepared_encode", "body_encode", "body_budget", "registration_expired", "confirmation_unavailable", "confirmation_changed", "token_entropy", "registration_budget", "submit_shape", "token_missing", "token_peer_mismatch", "client_generation_mismatch", "server_generation_mismatch", "context_mismatch", "registered_parent_mismatch", "registered_height_mismatch", "registered_algorithm_mismatch", "registered_payout_mismatch", "token_expired", "deadline_mismatch", "candidate_decode", "candidate_binding", "candidate_freshness", "proof_rejected", "proof_duplicate", "proof_budget", "processing_unknown", "processing_failed", "processing_incomplete", "recovered_panic", "backend_missing", "head_unavailable", "state_unavailable", "pending_head_mismatch", "context_revoked", "local_failure", "candidate_encode", "submission_budget", "submission_queue_full", "request_entropy", "missing_handoff"}

func (p Predicate) String() string {
	if int(p) < len(predicateNames) {
		return predicateNames[p]
	}
	return "unknown"
}
func (p Predicate) MarshalJSON() ([]byte, error) { return json.Marshal(p.String()) }

type Status uint8

const UnknownStatus Status = 0

var statusNames = [...]string{"UNCONFIRMED", "COMPATIBLE", "DISABLED", "UNAUTHORIZED", "NOT_READY", "MALFORMED", "BUSY", "STALE", "INVALID", "DUPLICATE", "REGISTERED", "PROCESSED", "PROCESSING_ERROR", "UNKNOWN_OUTCOME"}

func StatusOf(s string) Status {
	for i, name := range statusNames {
		if s == name {
			return Status(i)
		}
	}
	return UnknownStatus
}
func (s Status) MarshalJSON() ([]byte, error) {
	if int(s) >= len(statusNames) {
		s = UnknownStatus
	}
	return json.Marshal(statusNames[s])
}

// Event contains scalar evidence and bounded server-generated hexadecimal job IDs.
// No arbitrary strings, errors,
// tokens, payloads, payout addresses or auxiliary signatures can be attached.
// Epoch is client-local and joins the provider's Request; it is never sent as authority.
type Event struct {
	Evidence         string `json:"evidence,omitempty"`
	WireRequestID    uint32 `json:"wire_request_id,omitempty"`
	WireRequestKnown bool   `json:"wire_request_known,omitempty"`
	ConnectNS        int64  `json:"connect_ns,omitempty"`
	OpenStreamNS     int64  `json:"open_stream_ns,omitempty"`
	WireRTTNS        int64  `json:"wire_rtt_ns,omitempty"`
	ResponseDecodeNS int64  `json:"response_decode_ns,omitempty"`

	AccountingVersion        uint8  `json:"accounting_version,omitempty"`
	ShareRejectReason        string `json:"share_reject_reason,omitempty"`
	ShareDecisionStage       string `json:"share_decision_stage,omitempty"`
	ShareStructural          string `json:"share_structural,omitempty"`
	ShareLookup              string `json:"share_lookup,omitempty"`
	ShareAuthorization       string `json:"share_authorization,omitempty"`
	ShareDifficulty          string `json:"share_difficulty,omitempty"`
	ShareProof               string `json:"share_proof,omitempty"`
	ShareNativeQualification string `json:"share_native_qualification,omitempty"`
	ShareNativeSubmission    string `json:"share_native_submission,omitempty"`

	HeadSettlingAttempt     uint8       `json:"head_settling_attempt,omitempty"`
	HeadSettlingOutcome     uint8       `json:"head_settling_outcome,omitempty"`
	HeadSettlingUntilNS     int64       `json:"head_settling_until_monotonic_ns,omitempty"`
	RefreshTrigger          uint8       `json:"refresh_trigger,omitempty"`
	HintCount               uint64      `json:"hint_count,omitempty"`
	HintCoalesced           uint64      `json:"hint_coalesced,omitempty"`
	HintRateLimited         bool        `json:"hint_rate_limited,omitempty"`
	HintObservedMonotonicNS int64       `json:"hint_observed_monotonic_ns,omitempty"`
	HintToStartNS           int64       `json:"hint_to_start_ns,omitempty"`
	HintToAuthorizationNS   int64       `json:"hint_to_authorization_ns,omitempty"`
	LatestNotifyMonotonicNS int64       `json:"latest_notify_monotonic_ns,omitempty"`
	JobOrderKnown           bool        `json:"job_order_known"`
	Attempt                 uint64      `json:"attempt,omitempty"`
	StateMonotonicNS        int64       `json:"state_monotonic_ns,omitempty"`
	Task                    uint64      `json:"task,omitempty"`
	MonotonicNS             int64       `json:"monotonic_ns"`
	StartedMonotonicNS      int64       `json:"started_monotonic_ns,omitempty"`
	DurationNS              int64       `json:"duration_ns,omitempty"`
	Session                 uint64      `json:"session,omitempty"`
	JobID                   string      `json:"job_id,omitempty"`
	LatestJobID             string      `json:"latest_job_id,omitempty"`
	Seal                    common.Hash `json:"seal"`
	NewerNotified           bool        `json:"newer_notified"`
	NotifyInProgress        bool        `json:"notify_in_progress"`
	TrailingNS              int64       `json:"trailing_ns,omitempty"`
	CurrentGeneration       uint64      `json:"current_generation,omitempty"`
	CurrentParent           common.Hash `json:"current_parent"`
	CoordinatorSuspended    bool        `json:"coordinator_suspended"`
	CoordinatorKnown        bool        `json:"coordinator_known"`
	Revocation              uint64      `json:"revocation,omitempty"`
	CurrentRevocation       uint64      `json:"current_revocation,omitempty"`
	AuthorizationChecked    bool        `json:"authorization_checked"`
	AuthorizationPassed     bool        `json:"authorization_passed"`

	Kind                      Kind        `json:"stage"`
	Predicate                 Predicate   `json:"predicate"`
	Status                    Status      `json:"status"`
	At                        time.Time   `json:"at"`
	StartedNS                 int64       `json:"started_ns,omitempty"`
	Request                   common.Hash `json:"request"`
	Registration              common.Hash `json:"registration"`
	Parent                    common.Hash `json:"parent"`
	SelectedParent            common.Hash `json:"selected_parent"`
	PreviousParent            common.Hash `json:"previous_parent"`
	ClientGeneration          uint64      `json:"client_generation"`
	RequestedServerGeneration uint64      `json:"requested_server_generation"`
	ServerGeneration          uint64      `json:"server_generation"`
	PreviousGeneration        uint64      `json:"previous_generation"`
	Epoch                     uint64      `json:"epoch"`
	CurrentEpoch              uint64      `json:"current_epoch"`
	Height                    uint64      `json:"height"`
	SelectedHeight            uint64      `json:"selected_height"`
	Transitions               uint64      `json:"transitions"`
	Operation                 uint32      `json:"operation"`
	Algorithm                 uint32      `json:"algorithm"`
	UntilMS                   int64       `json:"until_ms,omitempty"`
	LocalUntilMS              int64       `json:"local_until_ms,omitempty"`
	ContextKnown              bool        `json:"context_known"`
	Ready                     bool        `json:"ready"`
	ReadinessKnown            bool        `json:"readiness_known"`
	Stable                    bool        `json:"stable"`
	Admitted                  bool        `json:"admitted"`
	ProofChecked              bool        `json:"proof_checked"`
	ProofCheckKnown           bool        `json:"proof_check_known"`
	ProofValidated            bool        `json:"proof_validated"`
	LocalProofChecked         bool        `json:"local_proof_checked"`
	LocalProofValidated       bool        `json:"local_proof_validated"`
	Processed                 bool        `json:"processed"`
}

type Stats struct{ Attempted, Dropped, Written, WriteErrors uint64 }
type queued struct {
	Event
	sequence uint64
}
type Recorder struct {
	ctx         context.Context
	queue       chan queued
	done        chan struct{}
	writer      io.Writer
	instance    string
	now         func() time.Time
	mu          sync.Mutex
	window      int64
	used        int
	sequence    uint64
	closed      bool
	attempted   atomic.Uint64
	dropped     atomic.Uint64
	written     atomic.Uint64
	writeErrors atomic.Uint64
}

// New owns one writer goroutine until ctx cancellation. A blocked Writer can
// block that one goroutine, never a producer; cancellation cannot interrupt an
// arbitrary io.Writer. The caller owns the writer's lifecycle.
func New(ctx context.Context, w io.Writer) *Recorder {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil { // Diagnostic namespace, not a credential.
		copy(id[:], time.Now().UTC().Format("150405.000000000"))
	}
	r := &Recorder{ctx: ctx, queue: make(chan queued, QueueCapacity), done: make(chan struct{}), writer: w, instance: hex.EncodeToString(id[:]), now: time.Now}
	go r.run()
	return r
}

// The monotonic origin is shared by every recorder in this process. Values
// must never be compared between processes or restarts.
var monotonicOrigin = time.Now()

func Stamp(e Event, at time.Time) Event {
	e.At = at.UTC()
	e.MonotonicNS = at.Sub(monotonicOrigin).Nanoseconds()
	return e
}
func MonotonicNS(at time.Time) int64 { return at.Sub(monotonicOrigin).Nanoseconds() }

var defaultRecorder = New(context.Background(), os.Stdout)

// Emit does no encoding or I/O and never waits for the recorder mutex or sink.
// A nil receiver uses the process recorder; contexts/epochs remain observations.
func (r *Recorder) Emit(e Event) bool {
	if r == nil {
		r = defaultRecorder
	}
	r.attempted.Add(1)
	if r.ctx.Err() != nil || !r.mu.TryLock() {
		r.dropped.Add(1)
		return false
	}
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil {
		r.dropped.Add(1)
		return false
	}
	now := r.now()
	if e.MonotonicNS == 0 {
		e.MonotonicNS = MonotonicNS(time.Now())
	}
	// Job IDs are generated hexadecimal IDs, never miner-supplied arbitrary text.
	for _, id := range []string{e.JobID, e.LatestJobID} {
		if len(id) > 32 {
			r.dropped.Add(1)
			return false
		}
		for _, c := range id {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				r.dropped.Add(1)
				return false
			}
		}
	}
	if e.At.IsZero() {
		e.At = now.UTC()
	} else {
		e.At = e.At.UTC()
	}
	if window := now.Unix(); window != r.window {
		r.window, r.used = window, 0
	}
	if r.used >= RateLimit {
		r.dropped.Add(1)
		return false
	}
	r.used++
	r.sequence++
	select {
	case r.queue <- queued{e, r.sequence}:
		return true
	default:
		r.dropped.Add(1)
		return false
	}
}
func (r *Recorder) Stats() Stats {
	return Stats{r.attempted.Load(), r.dropped.Load(), r.written.Load(), r.writeErrors.Load()}
}
func (r *Recorder) run() {
	defer func() {
		r.mu.Lock()
		r.closed = true
		for len(r.queue) > 0 {
			<-r.queue
			r.dropped.Add(1)
		}
		r.mu.Unlock()
		close(r.done)
	}()
	for {
		select {
		case <-r.ctx.Done():
			return
		case e := <-r.queue:
			record := struct {
				Event
				Instance    string `json:"instance"`
				Sequence    uint64 `json:"sequence"`
				Dropped     uint64 `json:"dropped"`
				WriteErrors uint64 `json:"write_errors"`
			}{e.Event, r.instance, e.sequence, r.dropped.Load(), r.writeErrors.Load()}
			raw, err := json.Marshal(record)
			if err != nil || len(raw)+len("[NATIVE DIAGNOSTIC] \n") > MaxRecordBytes {
				r.dropped.Add(1)
				continue
			}
			line := append(append([]byte("[NATIVE DIAGNOSTIC] "), raw...), '\n')
			if !r.write(line) {
				r.writeErrors.Add(1)
			} else {
				r.written.Add(1)
			}
		}
	}
}
func (r *Recorder) write(p []byte) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	n, err := r.writer.Write(p)
	return err == nil && n == len(p)
}

// Proof describes local qualification evidence, separately from provider receipts.
type Proof struct{ Checked, Validated bool }
