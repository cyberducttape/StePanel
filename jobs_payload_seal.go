package stepanel

// Durable job payload sealing: payloads are encrypted at rest under the
// payload key, bound to their job, and re-sealed when the key rotates or a
// legacy unsealed payload is found.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cyberducttape/StePanel/internal/secretbox"
)

var encryptedJobPayloadPrefix = []byte("SPJ1")

// errJobPayloadKeyUnavailable distinguishes a worker configuration problem
// from a permanently unreadable payload. Callers must leave the durable row
// untouched so another correctly configured worker can process it later.
var errJobPayloadKeyUnavailable = errors.New("job payload encryption key is unavailable")

// jobPayloadResealBatch bounds the rows read and rewritten per transaction
// when re-sealing job payloads, so a large job history never becomes one long
// scan or transaction.
var jobPayloadResealBatch = 500

// resealJobPayloads walks the jobs table in ID order, jobPayloadResealBatch
// rows at a time, and re-seals under the current key every payload that
// stale selects, rewriting each batch in one transaction. A row is replaced
// only if it is unchanged since it was read; a row changed meanwhile is left
// for another pass. progress, when set, is called after each batch.
func (j *Jobs) resealJobPayloads(ctx context.Context, stale func(*Job, []byte) (bool, error), open func(*Job, []byte) ([]byte, error), progress func(scanned, resealed int)) (int, error) {
	total := 0
	for pass := 0; pass < 5; pass++ {
		missed, scanned := 0, 0
		cursor := ""
		for {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			batch, err := j.readResealBatch(ctx, cursor)
			if err != nil {
				return total, err
			}
			if len(batch) == 0 {
				break
			}
			cursor = batch[len(batch)-1].id
			scanned += len(batch)
			resealed, batchMissed, err := j.resealBatch(ctx, batch, stale, open)
			if err != nil {
				return total, err
			}
			total += resealed
			missed += batchMissed
			if progress != nil {
				progress(scanned, total)
			}
			if len(batch) < jobPayloadResealBatch {
				break
			}
		}
		if missed == 0 {
			return total, nil
		}
	}
	return total, errors.New("job payloads kept changing during re-sealing")
}

type resealJobRow struct {
	id        string
	raw       []byte
	persisted persistedJob
}

func (j *Jobs) readResealBatch(ctx context.Context, cursor string) ([]resealJobRow, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT id, payload FROM jobs WHERE id > ? ORDER BY id LIMIT ?`, cursor, jobPayloadResealBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []resealJobRow
	for rows.Next() {
		var row resealJobRow
		if err := rows.Scan(&row.id, &row.raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(row.raw, &row.persisted); err != nil {
			return nil, fmt.Errorf("decode job %s: %w", row.id, err)
		}
		if row.persisted.Job.ID != row.id {
			return nil, fmt.Errorf("job row %s holds the record of job %s", row.id, row.persisted.Job.ID)
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

// resealBatch re-seals the stale payloads of one batch in one transaction and
// reports how many were rewritten and how many had changed since the read.
func (j *Jobs) resealBatch(ctx context.Context, batch []resealJobRow, stale func(*Job, []byte) (bool, error), open func(*Job, []byte) ([]byte, error)) (int, int, error) {
	type rewrite struct {
		id         string
		raw, value []byte
	}
	var rewrites []rewrite
	for _, row := range batch {
		job := row.persisted.Job
		payload := decodePersistedJobPayload(row.persisted.Payload)
		needed, err := stale(&job, payload)
		if err != nil {
			return 0, 0, fmt.Errorf("job %s: %w", row.id, err)
		}
		if !needed {
			continue
		}
		opened, err := open(&job, payload)
		if err != nil {
			return 0, 0, fmt.Errorf("open payload of job %s: %w", row.id, err)
		}
		job.Payload = opened
		sealed, err := j.sealPayload(&job)
		if err != nil {
			return 0, 0, err
		}
		encoded, err := json.Marshal(sealed)
		if err != nil {
			return 0, 0, err
		}
		data, err := json.Marshal(&persistedJob{Job: job, Payload: encoded})
		if err != nil {
			return 0, 0, err
		}
		rewrites = append(rewrites, rewrite{id: row.id, raw: row.raw, value: data})
	}
	if len(rewrites) == 0 {
		return 0, 0, nil
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	resealed, missed := 0, 0
	for _, item := range rewrites {
		result, err := tx.ExecContext(ctx, `UPDATE jobs SET payload = ? WHERE id = ? AND payload = ?`, item.value, item.id, item.raw)
		if err != nil {
			return 0, 0, fmt.Errorf("re-seal job %s: %w", item.id, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if changed == 1 {
			resealed++
		} else {
			missed++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit job payload re-seal batch: %w", err)
	}
	return resealed, missed, nil
}

// ResealRotatedPayloads re-seals, in bounded batches, every job payload that
// still opens only with a previous STEPANEL_ACCOUNT_KEY. The service keeps
// running meanwhile, because payloads open under either key, and the work is
// resumable: a re-sealed row opens with the current key and is skipped. Keep
// the previous key configured until this reports completion.
func (j *Jobs) ResealRotatedPayloads(ctx context.Context, progress func(scanned, resealed int)) (int, error) {
	if j.payloadBox == nil || !j.payloadBox.HasPrevious() {
		return 0, nil
	}
	stale := func(job *Job, payload []byte) (bool, error) {
		if !secretbox.IsSealed(payload) {
			return false, nil
		}
		_, previous, err := j.payloadBox.OpenReportingPrevious(payload, job.ID, job.Kind, job.User)
		if err != nil {
			return false, fmt.Errorf("payload opens with neither the current nor a previous key: %w", err)
		}
		return previous, nil
	}
	open := func(job *Job, payload []byte) ([]byte, error) {
		return j.payloadBox.Open(payload, job.ID, job.Kind, job.User)
	}
	return j.resealJobPayloads(ctx, stale, open, progress)
}

func jobPayloadKey(value string) []byte {
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

// resealLegacyPayloads re-seals, in bounded batches, payloads written before
// context-bound sealing (unsealed or SPJ1). It completes before the store
// records the migration, so it runs at startup. Each row is updated only if
// unchanged since it was read, so a concurrent claim is never reverted.
func (j *Jobs) resealLegacyPayloads() error {
	stale := func(_ *Job, payload []byte) (bool, error) {
		return len(payload) > 0 && !secretbox.IsSealed(payload), nil
	}
	_, err := j.resealJobPayloads(context.Background(), stale, j.openPayload, nil)
	return err
}

// sealPayload seals a job payload bound to the job's ID, kind and owner, so
// a payload cannot be moved to another job (for example to replay a restore
// request against a different site).
func (j *Jobs) sealPayload(item *Job) ([]byte, error) {
	if j.payloadBox == nil || len(item.Payload) == 0 {
		return append([]byte(nil), item.Payload...), nil
	}
	return j.payloadBox.Seal(item.Payload, item.ID, item.Kind, item.User)
}

// openPayload opens a persisted payload for item. Payloads sealed without
// context binding (SPJ1) or stored unsealed while a key is configured are
// accepted only until the store has been migrated.
func (j *Jobs) openPayload(item *Job, payload []byte) ([]byte, error) {
	switch {
	case secretbox.IsSealed(payload):
		if j.payloadBox == nil {
			return nil, fmt.Errorf("%w: encrypted payload requires STEPANEL_ACCOUNT_KEY", errJobPayloadKeyUnavailable)
		}
		return j.payloadBox.Open(payload, item.ID, item.Kind, item.User)
	case bytes.HasPrefix(payload, encryptedJobPayloadPrefix):
		if len(j.payloadKey) == 0 {
			return nil, fmt.Errorf("%w: encrypted payload requires STEPANEL_ACCOUNT_KEY", errJobPayloadKeyUnavailable)
		}
		if !j.legacyPayloads.Load() {
			return nil, errors.New("job payload is not bound to its job; legacy ciphertexts are no longer accepted")
		}
		opened, err := secretbox.OpenLegacyWithKey(j.payloadKey, payload[len(encryptedJobPayloadPrefix):])
		if err != nil {
			return nil, err
		}
		j.legacyPayloadsSeen.Store(true)
		return opened, nil
	case j.payloadBox == nil || len(payload) == 0:
		return payload, nil
	case j.legacyPayloads.Load():
		// Written before payload encryption was enabled.
		j.legacyPayloadsSeen.Store(true)
		return payload, nil
	default:
		return nil, errors.New("unsealed job payload refused while payload encryption is enabled")
	}
}

func (j *Jobs) PayloadEncryptionEnabled() bool { return len(j.payloadKey) > 0 }
