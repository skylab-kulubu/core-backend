package certificate

import (
	"bytes"
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
)

func (s *MemoryStore) ListTemplates(_ context.Context, filter TemplateFilter) ([]Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Template, 0, len(s.templates))
	for _, item := range s.templates {
		if item.ArchivedAt == nil && sameEvent(item.EventID, filter.EventID) {
			item.PublishedVersion = s.latestVersionLocked(item.ID)
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *MemoryStore) GetTemplate(_ context.Context, id uuid.UUID) (Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.templates[id]
	if !ok {
		return Template{}, ErrNotFound
	}
	item.PublishedVersion = s.latestVersionLocked(id)
	return item, nil
}

func (s *MemoryStore) CreateTemplate(_ context.Context, item Template) (Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if item.ID == uuid.Nil {
		item.ID = uuid.New()
	}
	if _, exists := s.templates[item.ID]; exists {
		return Template{}, ErrConflict
	}
	for _, other := range s.templates {
		if item.EventID != nil && other.ArchivedAt == nil && sameEvent(other.EventID, item.EventID) {
			return Template{}, ErrConflict
		}
	}
	now := time.Now().UTC()
	item.CreatedAt, item.UpdatedAt = now, now
	s.templates[item.ID] = item
	return item, nil
}

// sameEvent reports whether a and b name the same Event, or both none.
func sameEvent(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *MemoryStore) UpdateTemplate(_ context.Context, item Template) (Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.templates[item.ID]; !exists {
		return Template{}, ErrNotFound
	}
	item.UpdatedAt = time.Now().UTC()
	s.templates[item.ID] = item
	return item, nil
}

func (s *MemoryStore) ListPendingAssetServingPolicy(_ context.Context, after uuid.UUID, limit int) ([]TemplateVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TemplateVersion, 0)
	for _, version := range s.versions {
		if version.AssetServingPolicyApplied || bytes.Compare(version.ID[:], after[:]) <= 0 {
			continue
		}
		out = append(out, version)
	}
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i].ID[:], out[j].ID[:]) < 0 })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryStore) SetAssetServingPolicyApplied(_ context.Context, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	version, ok := s.versions[id]
	if !ok {
		return ErrNotFound
	}
	version.AssetServingPolicyApplied = true
	s.versions[id] = version
	return nil
}

func (s *MemoryStore) CreateVersion(_ context.Context, version TemplateVersion) (TemplateVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.templates[version.TemplateID]; !exists {
		return TemplateVersion{}, ErrNotFound
	}
	if version.ID == uuid.Nil {
		version.ID = uuid.New()
	}
	for _, existing := range s.versions {
		if existing.TemplateID == version.TemplateID && existing.Version >= version.Version {
			version.Version = existing.Version + 1
		}
	}
	if version.Version == 0 {
		version.Version = 1
	}
	version.PublishedAt = time.Now().UTC()
	s.versions[version.ID] = version
	return version, nil
}

func (s *MemoryStore) LatestVersion(_ context.Context, templateID uuid.UUID) (TemplateVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	version := s.latestVersionLocked(templateID)
	if version == nil {
		return TemplateVersion{}, ErrNotFound
	}
	return *version, nil
}

func (s *MemoryStore) latestVersionLocked(templateID uuid.UUID) *TemplateVersion {
	var latest *TemplateVersion
	for _, candidate := range s.versions {
		if candidate.TemplateID != templateID || (latest != nil && latest.Version >= candidate.Version) {
			continue
		}
		copy := candidate
		latest = &copy
	}
	return latest
}

func (s *MemoryStore) GetVersion(_ context.Context, id uuid.UUID) (TemplateVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	version, ok := s.versions[id]
	if !ok {
		return TemplateVersion{}, ErrNotFound
	}
	return version, nil
}

func (s *MemoryStore) GetBinding(_ context.Context, scope, scopeKey string) (Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	binding, ok := s.bindings[scope+"\x00"+scopeKey]
	if !ok {
		return Binding{}, ErrNotFound
	}
	return binding, nil
}

func (s *MemoryStore) ListBindings(context.Context) ([]Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Binding, 0, len(s.bindings))
	for _, binding := range s.bindings {
		out = append(out, binding)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope == out[j].Scope {
			return out[i].ScopeKey < out[j].ScopeKey
		}
		return out[i].Scope < out[j].Scope
	})
	return out, nil
}

func (s *MemoryStore) SetBinding(_ context.Context, binding Binding) (Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if binding.ID == uuid.Nil {
		binding.ID = uuid.New()
	}
	binding.UpdatedAt = time.Now().UTC()
	s.bindings[binding.Scope+"\x00"+binding.ScopeKey] = binding
	return binding, nil
}

func (s *MemoryStore) DeleteBinding(_ context.Context, scope, scopeKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := scope + "\x00" + scopeKey
	if _, ok := s.bindings[key]; !ok {
		return ErrNotFound
	}
	delete(s.bindings, key)
	return nil
}

func (s *MemoryStore) CreateBatch(_ context.Context, batch Batch, ticketIDs []uuid.UUID) (Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if batch.ID == uuid.Nil {
		batch.ID = uuid.New()
	}
	now := time.Now().UTC()
	if batch.Reason == "finalization" {
		if _, exists := s.finalizedAt[batch.EventID]; exists {
			return Batch{}, ErrConflict
		}
		s.finalizedAt[batch.EventID] = now
		s.finalizedSource[batch.EventID] = finalizedSource(batch)
	}
	if batch.Replaces != nil {
		old := s.byID[*batch.Replaces].cert
		for _, job := range s.jobs {
			if job.TicketID == old.TicketID && (job.Status == "queued" || job.Status == "running") {
				return Batch{}, ErrConflict
			}
		}
		for _, rec := range s.byID {
			if rec.cert.TicketID == old.TicketID && rec.cert.IssuedAt.After(old.IssuedAt) {
				return Batch{}, conflict(CodeReplaced)
			}
		}
	}
	batch.CreatedAt = now
	batch.TotalCount = len(ticketIDs)
	batch.QueuedCount = len(ticketIDs)
	batch.Status = "queued"
	if len(ticketIDs) == 0 {
		batch.Status = "completed"
		batch.CompletedAt = &now
	}
	for _, ticketID := range ticketIDs {
		job := Job{ID: uuid.New(), BatchID: batch.ID, EventID: batch.EventID, TicketID: ticketID, Status: "queued", NextAttemptAt: now, CreatedAt: now}
		s.jobs[job.ID] = job
		batch.Jobs = append(batch.Jobs, job)
	}
	s.batches[batch.ID] = batch
	if batch.Reason == "finalization" && batch.FinalizedSource == FinalizedAuto {
		s.autoFinalizedMails = append(s.autoFinalizedMails, batch.ID)
	}
	return batch, nil
}

// AutoFinalizedMails are the automatic finalizations' batch ids whose
// publisher's mail is owed, as mail_outbox would hold them (tests).
func (s *MemoryStore) AutoFinalizedMails() []uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uuid.UUID(nil), s.autoFinalizedMails...)
}

func (s *MemoryStore) GetBatch(_ context.Context, id uuid.UUID) (Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch, ok := s.batches[id]
	if !ok {
		return Batch{}, ErrNotFound
	}
	batch.Jobs = nil
	for _, job := range s.jobs {
		if job.BatchID == id {
			batch.Jobs = append(batch.Jobs, job)
		}
	}
	return batch, nil
}

func (s *MemoryStore) ListBatches(_ context.Context, eventID uuid.UUID) ([]Batch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Batch, 0)
	for _, batch := range s.batches {
		if batch.EventID == eventID {
			batch.Jobs = nil
			out = append(out, batch)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryStore) ClaimJobs(_ context.Context, limit int, lease time.Duration) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 10
	}
	now := time.Now().UTC()
	leaseToken := uuid.New()
	out := make([]Job, 0, limit)
	for id, job := range s.jobs {
		claimable := job.Status == "queued" && !job.NextAttemptAt.After(now)
		claimable = claimable || (job.Status == "running" && job.LeaseUntil != nil && job.LeaseUntil.Before(now))
		if !claimable {
			continue
		}
		until := now.Add(lease)
		job.Status, job.LeaseUntil, job.LeaseToken = "running", &until, leaseToken
		job.AttemptCount++
		if job.StartedAt == nil {
			job.StartedAt = &now
		}
		s.jobs[id] = job
		batch := s.batches[job.BatchID]
		batch.Status = "running"
		if batch.StartedAt == nil {
			batch.StartedAt = &now
		}
		s.batches[batch.ID] = batch
		out = append(out, job)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// heldLocked returns the job when it is still running under leaseToken.
func (s *MemoryStore) heldLocked(jobID, leaseToken uuid.UUID) (Job, error) {
	job, ok := s.jobs[jobID]
	if !ok || job.Status != "running" || job.LeaseToken != leaseToken {
		return Job{}, ErrLeaseLost
	}
	return job, nil
}

func (s *MemoryStore) RenewJobLease(_ context.Context, jobID, leaseToken uuid.UUID, lease time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, err := s.heldLocked(jobID, leaseToken)
	if err != nil {
		return err
	}
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	until := time.Now().UTC().Add(lease)
	job.LeaseUntil = &until
	s.jobs[jobID] = job
	return nil
}

func (s *MemoryStore) CompleteJob(_ context.Context, jobID, leaseToken, certificateID uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, err := s.heldLocked(jobID, leaseToken)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	job.Status, job.CertificateID, job.CompletedAt, job.LeaseUntil, job.LeaseToken = "issued", &certificateID, &now, nil, uuid.Nil
	s.jobs[jobID] = job
	s.refreshBatchLocked(job.BatchID)
	return nil
}

func (s *MemoryStore) FailJob(_ context.Context, jobID, leaseToken uuid.UUID, errorCode string, retryAt time.Time, terminal bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, err := s.heldLocked(jobID, leaseToken)
	if err != nil {
		return err
	}
	job.Status, job.ErrorCode, job.NextAttemptAt, job.LeaseUntil, job.LeaseToken = "queued", errorCode, retryAt, nil, uuid.Nil
	if terminal {
		now := time.Now().UTC()
		job.Status, job.CompletedAt = "failed", &now
	}
	s.jobs[jobID] = job
	s.refreshBatchLocked(job.BatchID)
	return nil
}

// overtakenLocked is whether nothing is to come of a failed job
// (PostgresStore.RetryBatch).
func (s *MemoryStore) overtakenLocked(failed Job) bool {
	batch := s.batches[failed.BatchID]
	active, revoked := false, false
	for _, rec := range s.byID {
		if rec.cert.TicketID != failed.TicketID {
			continue
		}
		if batch.Reason == "reissue" && rec.cert.IssuedAt.After(batch.CreatedAt) && (rec.cert.JobID == nil || *rec.cert.JobID != failed.ID) {
			return true
		}
		active = active || rec.cert.RevokedAt == nil
		revoked = revoked || rec.cert.RevokedAt != nil && rec.cert.RevokedAt.After(batch.CreatedAt)
	}
	return revoked && !active
}

// waitsLocked is whether another job waits to take the place a reissue's
// failed job was to take.
func (s *MemoryStore) waitsLocked(failed Job) bool {
	if s.batches[failed.BatchID].Reason != "reissue" {
		return false
	}
	for _, job := range s.jobs {
		if job.TicketID == failed.TicketID && (job.Status == "queued" || job.Status == "running") {
			return true
		}
	}
	return false
}

func (s *MemoryStore) RetryBatch(_ context.Context, batchID uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ended := false, false
	now := time.Now().UTC()
	for id, job := range s.jobs {
		if job.BatchID != batchID || job.Status != "failed" {
			continue
		}
		switch {
		case s.overtakenLocked(job):
			job.Status, job.CompletedAt = "cancelled", &now
			ended = true
		case s.waitsLocked(job):
			continue
		default:
			job.Status, job.NextAttemptAt, job.CompletedAt, job.ErrorCode = "queued", now, nil, ""
			found = true
		}
		s.jobs[id] = job
	}
	if found || ended {
		s.refreshBatchLocked(batchID)
	}
	if !found {
		return ErrConflict
	}
	return nil
}

func (s *MemoryStore) FinalizeAttendance(_ context.Context, eventID, _ uuid.UUID) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	s.finalizedAt[eventID] = now
	s.finalizedSource[eventID] = FinalizedManual
	return now, nil
}

func (s *MemoryStore) AttendanceFinalization(_ context.Context, eventID uuid.UUID) (*Finalization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.finalizedAt[eventID]
	if !ok {
		return nil, nil
	}
	source := s.finalizedSource[eventID]
	if source == "" {
		source = FinalizedManual
	}
	return &Finalization{At: at, Source: source}, nil
}

func (s *MemoryStore) AttendanceFinalizedAt(_ context.Context, eventID uuid.UUID) (*time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.finalizedAt[eventID]
	if !ok {
		return nil, nil
	}
	return &value, nil
}

func (s *MemoryStore) JobCounts(_ context.Context, eventID uuid.UUID) (queued, failed int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.jobs {
		if job.EventID != eventID {
			continue
		}
		if job.Status == "queued" || job.Status == "running" {
			queued++
		}
		if job.Status == "failed" {
			failed++
		}
	}
	return queued, failed, nil
}

func (s *MemoryStore) refreshBatchLocked(batchID uuid.UUID) {
	batch, ok := s.batches[batchID]
	if !ok {
		return
	}
	batch.QueuedCount, batch.IssuedCount, batch.FailedCount = 0, 0, 0
	standing := 0
	for _, job := range s.jobs {
		if job.BatchID != batchID {
			continue
		}
		if job.Status != "cancelled" {
			standing++
		}
		switch job.Status {
		case "queued", "running":
			batch.QueuedCount++
		case "issued":
			batch.IssuedCount++
		case "failed":
			batch.FailedCount++
		}
	}
	if batch.QueuedCount > 0 {
		batch.Status = "running"
		batch.CompletedAt = nil
	} else {
		now := time.Now().UTC()
		batch.CompletedAt = &now
		switch {
		case standing == 0:
			batch.Status = "cancelled"
		case batch.IssuedCount == standing:
			batch.Status = "completed"
		case batch.FailedCount == standing:
			batch.Status = "failed"
		default:
			batch.Status = "partial"
		}
	}
	s.batches[batchID] = batch
}

// latestJobs is each of the Event's Tickets' latest job state: JobQueued
// (queued or running), JobFailed, or none (as PostgresStore.EventAttendance
// reads it).
func (s *MemoryStore) latestJobs(eventID uuid.UUID) map[uuid.UUID]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	latest := map[uuid.UUID]Job{}
	for _, job := range s.jobs {
		if job.EventID != eventID {
			continue
		}
		if seen, ok := latest[job.TicketID]; !ok || job.CreatedAt.After(seen.CreatedAt) ||
			(job.CreatedAt.Equal(seen.CreatedAt) && jobRank(job.Status) > jobRank(seen.Status)) {
			latest[job.TicketID] = job
		}
	}
	out := make(map[uuid.UUID]string, len(latest))
	for ticketID, job := range latest {
		switch job.Status {
		case "queued", "running":
			out[ticketID] = JobQueued
		case "failed":
			out[ticketID] = JobFailed
		}
	}
	return out
}

func jobRank(status string) int {
	switch status {
	case "queued", "running":
		return 2
	case "failed":
		return 1
	default:
		return 0
	}
}

// TemplatesUsingMedia lists the current templates whose draft or a
// published version links the Media.
func (s *MemoryStore) TemplatesUsingMedia(_ context.Context, mediaID uuid.UUID) ([]Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	using := map[uuid.UUID]bool{}
	for _, item := range s.templates {
		if item.ArchivedAt == nil && layoutLinks(item.DraftLayout, mediaID) {
			using[item.ID] = true
		}
	}
	for _, version := range s.versions {
		if _, ok := version.AssetManifest[mediaID.String()]; ok || layoutLinks(version.Layout, mediaID) {
			if item, found := s.templates[version.TemplateID]; found && item.ArchivedAt == nil {
				using[item.ID] = true
			}
		}
	}
	out := make([]Template, 0, len(using))
	for id := range using {
		out = append(out, s.templates[id])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID.String() < out[j].ID.String() })
	return out, nil
}

// layoutLinks is whether the layout links the Media.
func layoutLinks(layout Layout, mediaID uuid.UUID) bool {
	for _, id := range layoutLinkedIDs(layout) {
		if id == mediaID {
			return true
		}
	}
	return false
}
