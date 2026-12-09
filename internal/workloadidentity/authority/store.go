// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sync"
	"time"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
)

// Handle binds one CAS revision. Possession is not authorization: signing and
// acceptance independently resolve caller, records and current intent again.
type Handle struct {
	StreamSHA256  string
	Generation    uint64
	Revision      uint64
	BindingSHA256 string
}

type Transaction struct {
	Handle     Handle
	BindingRef identityv1.ObjectReference
	Phase      identityv1.GenerationPhase
	Worker     WorkerIdentity
	NotAfter   int64
	Result     FakeResult
	// Unresolved remains true through revocation after a possible signing call.
	Unresolved bool
}

// Store is sealed: only the memory model and qualified local durable backend
// implement its authorization-sensitive transitions. Neither is an issuer.
type Store interface {
	initialized() bool
	reserve(authorized, func() time.Time) (Handle, error)
	begin(Handle, authorized, func() time.Time) (Handle, error)
	accept(Handle, authorized, FakeResult, func() time.Time) (Handle, error)
	markUncertain(Handle) (Handle, error)
	revoke(Handle) (Handle, error)
}

// MemoryStore is test persistence only. Sharing this object across Fake
// instances retains spent generations; destroying it loses all state. It has
// no delete/reset/import API and must never be used for production issuance.
type MemoryStore struct {
	mu      sync.Mutex
	streams map[string][]Transaction
}

func NewMemoryStore() *MemoryStore       { return &MemoryStore{streams: make(map[string][]Transaction)} }
func (s *MemoryStore) initialized() bool { return s != nil }

// StreamSHA256 derives from immutable workload lineage rather than caller input,
// binding-record UID, runtime, device placement or key. A same-Pod move/restart
// therefore cannot bypass an unresolved previous generation with a new record.
func StreamSHA256(b workloadidentity.Binding) (string, error) {
	if b.Validate() != nil {
		return "", ErrDenied
	}
	value := struct {
		ClusterUID     string
		PodUID         string
		ContainerIndex uint32
	}{b.Placement.ClusterUID, b.Placement.PodUID, b.Placement.ContainerIndex}
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(append([]byte("cvk-identity-stream-v1\x00"), raw...))
	return hex.EncodeToString(sum[:]), nil
}

func (s *MemoryStore) reserve(a authorized, now func() time.Time) (Handle, error) {
	key, err := StreamSHA256(a.binding)
	if err != nil {
		return Handle{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streams == nil {
		s.streams = make(map[string][]Transaction)
	}
	records := s.streams[key]
	var last *Transaction
	if len(records) > 0 {
		last = &records[len(records)-1]
	}
	tx, err := reserveTransition(key, last, a, now())
	if err != nil {
		return Handle{}, err
	}
	s.streams[key] = append(records, tx)
	return tx.Handle, nil
}

func reserveTransition(key string, last *Transaction, a authorized, at time.Time) (Transaction, error) {
	if !a.validAt(at) {
		return Transaction{}, ErrDenied
	}
	expected := uint64(1)
	if last != nil {
		if last.Unresolved || last.Phase != identityv1.GenerationAccepted && last.Phase != identityv1.GenerationRevoked {
			return Transaction{}, ErrFenced
		}
		if last.Handle.Generation == math.MaxUint64 {
			return Transaction{}, ErrConflict
		}
		expected = last.Handle.Generation + 1
	}
	if a.binding.Generation != expected {
		return Transaction{}, ErrConflict
	}
	h := Handle{StreamSHA256: key, Generation: expected, Revision: 1, BindingSHA256: a.bindingSHA256}
	return Transaction{Handle: h, BindingRef: a.bindingRef, Phase: identityv1.GenerationReserved, Worker: a.worker, NotAfter: a.binding.NotAfter}, nil
}

// matchingLocked requires the newest revision of the newest generation. Old
// accepted/revoked records are retained for audit but cannot be stale writers.
func (s *MemoryStore) matchingLocked(h Handle) ([]Transaction, error) {
	records := s.streams[h.StreamSHA256]
	if len(records) == 0 || records[len(records)-1].Handle != h || h.Revision == math.MaxUint64 {
		return nil, ErrConflict
	}
	return records, nil
}

func (s *MemoryStore) begin(h Handle, a authorized, now func() time.Time) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.matchingLocked(h)
	if err != nil {
		return Handle{}, err
	}
	tx := &records[len(records)-1]
	return beginTransition(tx, a, now())
}

func beginTransition(tx *Transaction, a authorized, at time.Time) (Handle, error) {
	if tx.Phase != identityv1.GenerationReserved || !matchesAuthorization(*tx, a) {
		return Handle{}, ErrConflict
	}
	if !a.validAt(at) {
		return Handle{}, ErrDenied
	}
	tx.Phase = identityv1.GenerationSignRequested
	tx.Unresolved = true
	tx.Handle.Revision++
	return tx.Handle, nil
}

func matchesAuthorization(tx Transaction, a authorized) bool {
	return tx.Handle.Generation == a.binding.Generation && tx.Handle.BindingSHA256 == a.bindingSHA256 &&
		tx.BindingRef == a.bindingRef && tx.Worker == a.worker && tx.NotAfter == a.binding.NotAfter
}

func (s *MemoryStore) accept(h Handle, a authorized, result FakeResult, now func() time.Time) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.matchingLocked(h)
	if err != nil {
		return Handle{}, err
	}
	tx := &records[len(records)-1]
	return acceptTransition(tx, a, result, now())
}

func acceptTransition(tx *Transaction, a authorized, result FakeResult, at time.Time) (Handle, error) {
	if tx.Phase != identityv1.GenerationSignRequested || !matchesAuthorization(*tx, a) {
		return Handle{}, ErrConflict
	}
	b := a.binding
	if !a.validAt(at) || result.BindingSHA256 != a.bindingSHA256 || result.SPIFFEID != b.SPIFFEID ||
		result.CSRSHA256 != b.CSRSHA256 || result.SPKISHA256 != b.SPKISHA256 ||
		result.NotAfter > b.NotAfter || result.NotAfter <= at.Unix() {
		tx.Phase = identityv1.GenerationUncertain
		tx.Handle.Revision++
		return Handle{}, ErrDenied
	}
	tx.Phase = identityv1.GenerationAccepted
	tx.Unresolved = false
	tx.Result = result
	tx.Handle.Revision++
	return tx.Handle, nil
}

func (s *MemoryStore) markUncertain(h Handle) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records, err := s.matchingLocked(h)
	if err != nil {
		return Handle{}, err
	}
	tx := &records[len(records)-1]
	return uncertainTransition(tx)
}

func uncertainTransition(tx *Transaction) (Handle, error) {
	if tx.Phase != identityv1.GenerationSignRequested {
		return Handle{}, ErrConflict
	}
	tx.Phase = identityv1.GenerationUncertain
	tx.Handle.Revision++
	return tx.Handle, nil
}

func (s *MemoryStore) revoke(h Handle) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := s.streams[h.StreamSHA256]
	if h.Generation == 0 || h.Generation > uint64(len(records)) {
		return Handle{}, ErrConflict
	}
	tx := &records[h.Generation-1]
	if tx.Handle != h || h.Revision == math.MaxUint64 {
		return Handle{}, ErrConflict
	}
	return revokeTransition(tx)
}

func revokeTransition(tx *Transaction) (Handle, error) {
	if tx.Phase == identityv1.GenerationRevoked {
		return Handle{}, ErrConflict
	}
	tx.Phase = identityv1.GenerationRevoked
	tx.Handle.Revision++
	return tx.Handle, nil
}

// Transactions returns copies in generation order. It grants no mutation access
// and includes every spent generation, including revoked/uncertain tombstones.
func (s *MemoryStore) Transactions(streamSHA256 string) []Transaction {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Transaction(nil), s.streams[streamSHA256]...)
}
