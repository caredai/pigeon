package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// ErrIdempotencyMismatch means an Idempotency-Key was reused with a
// different request. The API layer maps it to INVALID_ARGUMENT (REST 422).
var ErrIdempotencyMismatch = errors.New("idempotency key reused with a different request")

// MaxIdempotencyKeyLen is the longest accepted Idempotency-Key.
const MaxIdempotencyKeyLen = 255

// Idempotency identifies a mutating request for deduplication. A zero value
// disables it.
type Idempotency struct {
	// Principal is the authenticated caller (API key or platform); keys of
	// different principals never collide.
	Principal string
	// Key is the client's Idempotency-Key header.
	Key string
}

// errIdempotencyRace rolls back a transaction that lost the race to store
// the same key; mutate then replays the winner's response.
var errIdempotencyRace = errors.New("control: idempotency key stored concurrently")

// requestHash identifies a request: the method name and its input as JSON.
// encoding/json writes struct fields in declaration order and sorts map
// keys, so equal inputs hash equally.
func requestHash(method string, in any) ([]byte, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("control: hash %s request: %w", method, err)
	}
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write(b)
	return h.Sum(nil), nil
}

// mutate runs fn in one transaction. With an idempotency key it first looks
// for a stored response: the same request replays it without running fn,
// a different request fails with ErrIdempotencyMismatch. Otherwise fn runs
// and its result is stored in the same transaction, so the record exists
// exactly when the write committed. Failed requests store nothing and may
// be retried with the same key.
func mutate[T any](s *Service, ctx context.Context, idem Idempotency, method string, in any, fn func(tx core.Tx, at time.Time) (T, error)) (T, error) {
	var zero T
	if idem.Key == "" {
		var out T
		err := s.store.InTx(ctx, func(tx core.Tx) error {
			var err error
			out, err = fn(tx, now())
			return err
		})
		if err != nil {
			return zero, err
		}
		return out, nil
	}
	if len(idem.Key) > MaxIdempotencyKeyLen {
		return zero, invalidf("idempotency key is longer than %d bytes", MaxIdempotencyKeyLen)
	}
	hash, err := requestHash(method, in)
	if err != nil {
		return zero, err
	}
	var out T
	err = s.store.InTx(ctx, func(tx core.Tx) error {
		at := now()
		replayed, err := replay(ctx, tx, idem, hash, at, &out)
		if err != nil || replayed {
			return err
		}
		if out, err = fn(tx, at); err != nil {
			return err
		}
		resp, err := json.Marshal(out)
		if err != nil {
			return fmt.Errorf("control: encode %s response: %w", method, err)
		}
		stored, err := tx.PutIdempotencyRecord(ctx, &core.IdempotencyRecord{
			Principal:   idem.Principal,
			Key:         idem.Key,
			RequestHash: hash,
			Response:    resp,
			CreatedAt:   at,
			ExpiresAt:   at.Add(s.cfg.IdempotencyTTL),
		})
		if err != nil {
			return err
		}
		if !stored {
			return errIdempotencyRace
		}
		return nil
	})
	if err == nil {
		return out, nil
	}
	if errors.Is(err, ErrIdempotencyMismatch) {
		return zero, err
	}
	// A concurrent request with the same key may have committed while this
	// one ran: under READ COMMITTED its record was invisible at the start,
	// and its writes made fn fail (a taken name, a lock) or the insert of
	// the key lose. If so, answer as that request did, and only with what
	// it stored: out may still hold this request's result, whose unstored
	// fields (a generated password) do not match the winner's writes.
	out = zero
	var replayed bool
	if rerr := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		replayed, err = replay(ctx, tx, idem, hash, now(), &out)
		return err
	}); rerr != nil {
		if errors.Is(rerr, ErrIdempotencyMismatch) {
			return zero, rerr
		}
		return zero, err
	}
	if replayed {
		return out, nil
	}
	return zero, err
}

// replay looks up idem. If a record exists it decodes the stored response
// into out and reports true, or fails with ErrIdempotencyMismatch if the
// record belongs to a different request.
func replay(ctx context.Context, tx core.Tx, idem Idempotency, hash []byte, at time.Time, out any) (bool, error) {
	rec, err := tx.GetIdempotencyRecord(ctx, idem.Principal, idem.Key, at)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case !bytes.Equal(rec.RequestHash, hash):
		return false, ErrIdempotencyMismatch
	}
	if err := json.Unmarshal(rec.Response, out); err != nil {
		return false, fmt.Errorf("control: decode stored response: %w", err)
	}
	return true, nil
}

// replayed answers a request from its stored response without running it,
// for requests that must do work outside the transaction (a storage
// query) before mutate: a replay must not depend on that work. ok is
// false when there is no key or no record; mutate then checks again.
func replayed[T any](s *Service, ctx context.Context, idem Idempotency, method string, in any) (out T, ok bool, err error) {
	if idem.Key == "" {
		return out, false, nil
	}
	if len(idem.Key) > MaxIdempotencyKeyLen {
		return out, false, invalidf("idempotency key is longer than %d bytes", MaxIdempotencyKeyLen)
	}
	hash, err := requestHash(method, in)
	if err != nil {
		return out, false, err
	}
	err = s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ok, err = replay(ctx, tx, idem, hash, now(), &out)
		return err
	})
	return out, ok, err
}

// read runs fn in a read-only transaction.
func read[T any](s *Service, ctx context.Context, fn func(tx core.Tx) (T, error)) (T, error) {
	var out T
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		out, err = fn(tx)
		return err
	})
	return out, err
}
