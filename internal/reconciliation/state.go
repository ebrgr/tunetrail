package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/ebrgr/tunetrail/internal/dedup"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/google/uuid"
)

var ErrChanged = errors.New("reconciliation changed; review it again")

// Store keeps admission and read-only planning in the existing ingestion pipeline.
type Store interface {
	ReconciliationProfileExists(context.Context, int32) error
	PreviewReconciliation(context.Context, int32, []ingest.Item) ([]string, error)
	AdmitOccurrence(context.Context, ingest.Batch) ([]ingest.Result, error)
	ReconciliationReceipts(context.Context, int32, []string) (map[string]string, error)
}
type Manager struct {
	Root   string
	Client Client
	Now    func() time.Time
	Store  Store
	// Wake tells the worker that Queue saved work (#156). Managers that queue and the one that runs
	// must share it, with a buffer of one so a signal raised while the worker is busy is kept.
	Wake chan struct{}
}
type Entry struct {
	Item                 ingest.Item
	Key, Status, Receipt string
}
type Job struct {
	Remembered                                 int      `json:"-"`
	Chosen                                     []string `json:",omitempty"`
	Imported, Finished                         int
	ForceNew                                   bool `json:",omitempty"`
	Total, Done                                int
	Version                                    int
	Profile                                    int32
	ID, Account, Phase, Digest, Error, Consent string
	ExportID                                   int64
	AvoidExportID                              int64 `json:",omitempty"`
	Updated, Next                              time.Time
	Entries                                    []Entry
}
type Choices struct {
	Version int
	Keys    map[string]bool
}

// clock uses an injected clock only for tests and deterministic presentation fixtures.
func (m Manager) clock() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// accountFile names an account through a digest; usernames never become filesystem paths.
func accountFile(dir, account string) string {
	return filepath.Join(dir, "excluded-"+ingest.Digest([]byte(account))+".json")
}

// readJob distinguishes absent state from corrupted or incompatible private files.
func readJob(dir string) (Job, error) {
	var j Job
	err := ReadJSON(filepath.Join(dir, "job.json"), &j)
	if errors.Is(err, os.ErrNotExist) {
		return Job{}, nil
	}
	if err != nil {
		return j, err
	}
	return j, validateJob(j)
}

// validateJob checks both page reads and worker checkpoints.
func validateJob(j Job) error {
	if j.Version != 1 || len(j.Entries) > MaxItems || j.ID == "" || j.Account == "" {
		return errors.New("invalid reconciliation job")
	}
	return nil
}

// choices returns only remembered exclusions for the authenticated remote account.
func choices(dir, account string) (Choices, error) {
	c := Choices{Version: 1, Keys: map[string]bool{}}
	if account == "" {
		return c, nil
	}
	err := ReadJSON(accountFile(dir, account), &c)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if c.Version != 1 || c.Keys == nil || len(c.Keys) > MaxItems {
		return c, errors.New("invalid reconciliation choices")
	}
	return c, nil
}

// applyChoices derives UI exclusions without rewriting original listen metadata.
func applyChoices(j *Job, c Choices) {
	for n := range j.Entries {
		e := &j.Entries[n]
		if e.Status == "excluded" && !c.Keys[e.Key] {
			e.Status = "new"
		}
		if e.Status == "new" && c.Keys[e.Key] {
			e.Status = "excluded"
		}
	}
}

// refresh updates duplicate and accepted outcomes without external calls or admission.
func (m Manager) refresh(ctx context.Context, p int32, j *Job) error {
	if len(j.Entries) == 0 {
		return nil
	}
	var items []ingest.Item
	if j.Phase != "importing" {
		items = make([]ingest.Item, len(j.Entries))
	}
	var ids []string
	for n, e := range j.Entries {
		if items != nil {
			items[n] = e.Item
		}
		if e.Receipt != "" {
			ids = append(ids, e.Receipt)
		}
	}
	// An active job revalidates under admission's writer lock; progress reads only durable outcomes.
	var decisions []string
	if j.Phase != "importing" {
		var err error
		decisions, err = m.Store.PreviewReconciliation(ctx, p, items)
		if err != nil {
			return err
		}
	}
	states, err := m.Store.ReconciliationReceipts(ctx, p, ids)
	if err != nil {
		return err
	}
	for n := range j.Entries {
		e := &j.Entries[n]
		if e.Receipt != "" {
			e.Status = states[e.Receipt]
			if len(decisions) > 0 && decisions[n] == "existing" && e.Status != "accepted" && e.Status != "duplicate" {
				e.Status = "existing"
			}
			if e.Status == "" {
				e.Status = "ambiguous"
			}
		} else if len(decisions) > 0 {
			e.Status = decisions[n]
		}
	}
	updateOutcome(j)

	return nil
}

// Load renews snapshot review time without contacting ListenBrainz or writing receipts on GETs.
func (m Manager) Load(ctx context.Context, p int32) (Job, error) {
	var job Job
	err := m.withProfile(ctx, p, func(dir string) error {
		var err error
		job, err = readJob(dir)
		if job.ID != "" && job.Profile != p {
			return ErrChanged
		}
		if err != nil {
			return err
		}
		// Renew only the stored timestamp; derived statuses and consent stay untouched.
		stored := job
		if job.Phase == "ready" || job.Phase == "complete" {
			job.Entries = append([]Entry(nil), job.Entries...)
		}
		if err = m.refresh(ctx, p, &job); err != nil {
			return err
		}
		c, err := choices(dir, job.Account)
		if err == nil {
			applyChoices(&job, c)
			job.Remembered = len(c.Keys)
		}
		if err == nil && (job.Phase == "ready" || job.Phase == "complete") {
			stored.Updated = m.clock()
			job.Updated = stored.Updated
			err = saveJob(dir, stored)
		}
		return err
	})
	return job, err
}

// saveJob persists the recovery cursor after every durable admission batch.
func saveJob(dir string, j Job) error { return WriteJSON(filepath.Join(dir, "job.json"), j) }

// Start validates ownership and queues/reuses the official export only after an explicit action.
func (m Manager) Start(ctx context.Context, p int32, token string) error {
	return m.start(ctx, p, token, false)
}

// StartFresh always asks the server for new export data after the explicit user action.
func (m Manager) StartFresh(ctx context.Context, p int32, token string) error {
	return m.start(ctx, p, token, true)
}

// start replaces only an idle local consultation; remembered exclusions live in separate files.
func (m Manager) start(ctx context.Context, p int32, token string, fresh bool) error {
	return m.withProfile(ctx, p, func(dir string) error {
		account, err := m.Client.Account(ctx, token)
		if err != nil {
			return err
		}
		old, err := readJob(dir)
		if err != nil {
			return err
		}
		if old.Account == account && (old.Phase == "importing" || old.Phase == "waiting" || old.Phase == "requesting") {
			return ErrChanged
		}
		j := Job{Version: 1, Profile: p, ID: uuid.NewString(), Account: account, Phase: "requesting", Updated: m.clock(), ForceNew: fresh}
		// A cancelled or failed export must not be selected again from the remote list.
		if old.Account == account && old.Phase == "failed" {
			j.AvoidExportID = old.ExportID
			if j.AvoidExportID == 0 {
				j.AvoidExportID = old.AvoidExportID
			}
		}
		if err := saveJob(dir, j); err != nil {
			return err
		}
		return m.exportStep(ctx, dir, token, &j)
	})
}

// exportStep saves the export ID immediately, so a timed-out creation is recovered by listing.
func (m Manager) exportStep(ctx context.Context, dir, token string, j *Job) error {
	var e Export
	var err error
	if j.ExportID == 0 && j.ForceNew {
		e, err = m.Client.Create(ctx, token)
	} else if j.ExportID == 0 {
		e, err = m.Client.begin(ctx, token, m.clock(), j.AvoidExportID)
	} else {
		e, err = m.Client.Status(ctx, token, j.ExportID)
	}
	if errors.Is(err, ErrNotFound) {
		return failExport(dir, j, "export_missing")
	}
	if err != nil {
		return err
	}
	j.ExportID = e.ID
	j.Phase = "waiting"
	j.Next = m.clock().Add(30 * time.Second)
	if err := saveJob(dir, *j); err != nil {
		return err
	}
	switch e.Status {
	case "failed":
		return failExport(dir, j, "export_failed")
	case "waiting", "in_progress":
		return nil
	case "completed":
		items, err := m.Client.Download(ctx, token, e.ID, dir)
		if err != nil {
			reason := "download_failed"
			if errors.Is(err, ErrLimit) {
				reason = "export_limit"
			} else if errors.Is(err, ErrFormat) {
				reason = "export_format"
			} else if errors.Is(err, ErrNotFound) {
				reason = "export_missing"
			}
			return failExport(dir, j, reason)
		}
		// Sorting gives overlapping exports a deterministic order; equal rows retain multiplicity.
		sort.SliceStable(items, func(a, b int) bool { return items[a].ListenedAt.After(items[b].ListenedAt) })
		counts := map[string]int{}
		for n := range items {
			items[n].Ordinal = n
			s := items[n].Snapshot
			identity, _ := json.Marshal(struct {
				At                                       int64
				Artist, Title, Release, Recording, Track string
			}{items[n].ListenedAt.Unix(), dedup.NormalizeName(s.Artist), dedup.NormalizeName(s.Title), dedup.NormalizeName(s.Release), s.Recording, s.TrackMBID})
			key := ingest.Digest(identity)
			counts[key]++
			j.Entries = append(j.Entries, Entry{Item: items[n], Key: key + ":" + strconv.Itoa(counts[key])})
		}
		data, err := json.Marshal(items)
		if err != nil {
			return err
		}
		j.Digest = ingest.Digest(data)
		j.Phase = "ready"
		j.Updated = m.clock()
		j.Next = time.Time{}
		if err := m.refresh(ctx, j.Profile, j); err != nil {
			return err
		}
		return saveJob(dir, *j)
	default:
		return ErrRemote
	}
}

// failExport stores only a fixed reason, never upstream text or credentials.
func failExport(dir string, j *Job, reason string) error {
	j.Phase, j.Error = "failed", reason
	j.Next = time.Time{}
	return saveJob(dir, *j)
}

// Cancel abandons only local export preparation; it never deletes anything remotely.
func (m Manager) Cancel(ctx context.Context, p int32, id string) error {
	return m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p || (j.Phase != "waiting" && j.Phase != "requesting") {
			return ErrChanged
		}
		return failExport(dir, &j, "export_cancelled")
	})
}

// Confirmation binds every eligible row, independent of visual filters.
func Confirmation(j Job) string {
	keys := []string{}
	for _, e := range j.Entries {
		if e.Status == "new" && e.Receipt == "" {
			keys = append(keys, e.Key)
		}
	}
	return confirmation(j, "all", keys)
}

// SelectedConfirmation validates a bounded page selection and binds its exact manifest order.
func SelectedConfirmation(j Job, selected []string) (string, []string, error) {
	if (j.Phase != "ready" && j.Phase != "complete") || len(selected) == 0 || len(selected) > 50 {
		return "", nil, ErrChanged
	}
	wanted := map[string]bool{}
	for _, key := range selected {
		if wanted[key] {
			return "", nil, ErrChanged
		}
		wanted[key] = true
	}
	var canonical []string
	for _, e := range j.Entries {
		if wanted[e.Key] && e.Status == "new" && e.Receipt == "" {
			canonical = append(canonical, e.Key)
		}
	}
	if len(canonical) != len(selected) {
		return "", nil, ErrChanged
	}
	return confirmation(j, "selected", canonical), canonical, nil
}

// confirmation includes the immutable snapshot digest and distinguishes all/selected consent.
func confirmation(j Job, mode string, keys []string) string {
	data, _ := json.Marshal([]any{j.ID, j.Account, j.Digest, mode, keys})
	return ingest.Digest(data)
}

// Update performs only explicitly requested export work; import consent is queued without a remote call.
func (m Manager) Update(ctx context.Context, p int32, token, id, consent string) error {
	if consent != "" {
		return m.Queue(ctx, p, id, consent, nil)
	}
	return m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p {
			return ErrChanged
		}
		if j.Phase == "importing" || j.Phase == "complete" {
			return nil
		}
		if j.Phase != "waiting" && j.Phase != "requesting" {
			return ErrChanged
		}
		if m.clock().Before(j.Next) {
			return nil
		}
		account, err := m.Client.Account(ctx, token)
		if err != nil {
			return err
		}
		if account != j.Account {
			return ErrChanged
		}
		return m.exportStep(ctx, dir, token, &j)
	})
}

// Queue persists exact user consent and returns before any receipt admission or external request.
func (m Manager) Queue(ctx context.Context, p int32, id, consent string, selected []string) error {
	marked := false
	err := m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p || consent == "" {
			return ErrChanged
		}
		if (j.Phase == "importing" || j.Phase == "complete") && consent == j.Consent {
			return nil
		}
		if j.Phase != "ready" && j.Phase != "complete" {
			return ErrChanged
		}
		if m.clock().Sub(j.Updated) > 30*time.Minute {
			return ErrChanged
		}
		if err := m.refresh(ctx, p, &j); err != nil {
			return err
		}
		choices, err := choices(dir, j.Account)
		if err != nil {
			return err
		}
		applyChoices(&j, choices)
		expected := Confirmation(j)
		var chosen []string
		if selected != nil {
			expected, chosen, err = SelectedConfirmation(j, selected)
			if err != nil {
				return err
			}
		} else {
			for _, e := range j.Entries {
				if e.Status == "new" && e.Receipt == "" {
					chosen = append(chosen, e.Key)
				}
			}
		}
		if expected != consent || len(chosen) == 0 {
			return ErrChanged
		}
		j.Chosen = chosen
		j.Consent = consent
		j.Total = len(chosen)
		j.Done = 0
		j.Imported = 0
		j.Finished = 0
		j.Error = ""
		j.Phase = "importing"
		// The marker comes first: a crash can leave idle work, but never lose confirmed durable work.
		if err := WriteJSON(filepath.Join(dir, "work.json"), workMarker{ID: j.ID}); err != nil {
			return err
		}
		marked = true
		return saveJob(dir, j)
	})
	// Wake after the files are written and the lock is free. A failed save may still have published
	// the job, and the worker removes a marker that has no work behind it.
	if marked {
		select {
		case m.Wake <- struct{}{}:
		default: // A signal is already pending, or no worker shares this manager.
		}
	}
	return err
}

// Finish clears only the consultation/result. History and per-account remembered choices are untouched.
func (m Manager) Finish(ctx context.Context, p int32, id string) error {
	return m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p || j.Phase != "complete" {
			return ErrChanged
		}
		if err := os.Remove(filepath.Join(dir, "job.json")); err != nil {
			return err
		}
		return removeWork(dir)
	})
}

// Exclude remembers reversible choices durably and never mutates remote or local listens.
func (m Manager) Exclude(ctx context.Context, p int32, id string, keys []string, restore bool) error {
	return m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p || (j.Phase != "ready" && j.Phase != "complete") {
			return ErrChanged
		}
		c, err := choices(dir, j.Account)
		if err != nil {
			return err
		}
		allowed := map[string]bool{}
		for _, e := range j.Entries {
			allowed[e.Key] = true
		}
		if len(keys) == 0 || len(keys) > 50 {
			return ErrChanged
		}
		for _, key := range keys {
			if !allowed[key] {
				return ErrChanged
			}
			if restore {
				delete(c.Keys, key)
			} else {
				c.Keys[key] = true
			}
		}
		if err := WriteJSON(accountFile(dir, j.Account), c); err != nil {
			return err
		}
		// Reviewing a selection renews the snapshot without changing its identity.
		j.Updated = m.clock()
		if restore && j.Phase == "complete" {
			j.Phase = "ready"
			j.Consent = ""
		}
		return saveJob(dir, j)
	})
}

// withProfile checks existence again after acquiring the same lock as profile deletion.
func (m Manager) withProfile(ctx context.Context, p int32, fn func(string) error) error {
	return WithProfile(ctx, m.Root, p, func(dir string) error {
		if err := m.Store.ReconciliationProfileExists(ctx, p); err != nil {
			return err
		}
		return fn(dir)
	})
}

// ClearExclusions restores remembered choices even when upstream edits removed their old fingerprints.
func (m Manager) ClearExclusions(ctx context.Context, p int32, id string) error {
	return m.withProfile(ctx, p, func(dir string) error {
		j, err := readJob(dir)
		if err != nil {
			return err
		}
		if j.ID != id || j.Profile != p || (j.Phase != "ready" && j.Phase != "complete") {
			return ErrChanged
		}
		if err := WriteJSON(accountFile(dir, j.Account), Choices{Version: 1, Keys: map[string]bool{}}); err != nil {
			return err
		}
		j.Updated = m.clock()
		if j.Phase == "complete" {
			j.Phase = "ready"
			j.Consent = ""
		}
		return saveJob(dir, j)
	})
}
