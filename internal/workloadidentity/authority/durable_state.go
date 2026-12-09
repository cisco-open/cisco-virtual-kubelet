// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/url"
	"strings"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	bolt "go.etcd.io/bbolt"
	"k8s.io/apimachinery/pkg/util/validation"
)

const durableVersion = 1

var metadataBucket = []byte("metadata")
var streamsBucket = []byte("streams")
var identityKey = []byte("identity")
var headKey = []byte("head")

type diskIdentity struct {
	Version int
	StoreID string
}
type diskEnvelope struct {
	Data   json.RawMessage
	SHA256 string
}

func generationKey(generation uint64) []byte {
	var key [8]byte
	binary.BigEndian.PutUint64(key[:], generation)
	return key[:]
}

// Checksums detect damaged/re-keyed records, not a malicious storage admin.
// Canonical exact JSON also rejects unknown/duplicate fields and trailing data.
func seal(value any, domain string) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, ErrStorage
	}
	sum := sha256.Sum256(append([]byte("cvk-authority-store-v1\x00"+domain+"\x00"), raw...))
	return json.Marshal(diskEnvelope{Data: raw, SHA256: hex.EncodeToString(sum[:])})
}
func unseal(raw []byte, domain string, value any) error {
	if len(raw) == 0 || len(raw) > 32*1024 {
		return ErrStorage
	}
	var envelope diskEnvelope
	if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope.Data, value) != nil {
		return ErrStorage
	}
	want, err := seal(value, domain)
	if err != nil || !bytes.Equal(raw, want) {
		return ErrStorage
	}
	return nil
}

func validHandle(h Handle) bool {
	return digestPattern.MatchString(h.StreamSHA256) && digestPattern.MatchString(h.BindingSHA256) && h.Generation > 0 && h.Revision > 0 && h.Revision < math.MaxUint64
}

func validStoredTransaction(tx Transaction) bool {
	if !validHandle(tx.Handle) || !validWorker(tx.Worker) || !validUUID(string(tx.BindingRef.UID)) || len(validation.IsDNS1123Subdomain(tx.BindingRef.Name)) != 0 || tx.NotAfter <= 0 {
		return false
	}
	zero := tx.Result == (FakeResult{})
	if !zero {
		r := tx.Result
		u, err := url.Parse(r.SPIFFEID)
		if r.BindingSHA256 != tx.Handle.BindingSHA256 || !digestPattern.MatchString(r.CSRSHA256) || !digestPattern.MatchString(r.SPKISHA256) ||
			r.NotAfter <= 0 || r.NotAfter > tx.NotAfter || err != nil || u.Scheme != "spiffe" || u.Host == "" || !strings.HasPrefix(u.Path, "/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
	}
	switch tx.Phase {
	case identityv1.GenerationReserved:
		return tx.Handle.Revision == 1 && !tx.Unresolved && zero
	case identityv1.GenerationSignRequested:
		return tx.Handle.Revision == 2 && tx.Unresolved && zero
	case identityv1.GenerationAccepted:
		return tx.Handle.Revision == 3 && !tx.Unresolved && !zero
	case identityv1.GenerationUncertain:
		return tx.Handle.Revision == 3 && tx.Unresolved && zero
	case identityv1.GenerationRevoked:
		return tx.Handle.Revision == 2 && !tx.Unresolved && zero || tx.Handle.Revision == 3 && tx.Unresolved && zero ||
			tx.Handle.Revision == 4 && (tx.Unresolved && zero || !tx.Unresolved && !zero)
	}
	return false
}

func (s *DurableStore) recordDomain(stream string, generation uint64) string {
	return s.id + "/" + stream + "/" + string(generationKey(generation))
}
func (s *DurableStore) readRecord(b *bolt.Bucket, stream string, generation uint64) (Transaction, error) {
	var record Transaction
	if b == nil || unseal(b.Get(generationKey(generation)), s.recordDomain(stream, generation), &record) != nil || !validStoredTransaction(record) || record.Handle.StreamSHA256 != stream || record.Handle.Generation != generation {
		return record, ErrStorage
	}
	return record, nil
}
func (s *DurableStore) readHead(b *bolt.Bucket, stream string) (Transaction, error) {
	var head Handle
	if b == nil || unseal(b.Get(headKey), s.id+"/"+stream+"/head", &head) != nil || !validHandle(head) || head.StreamSHA256 != stream {
		return Transaction{}, ErrStorage
	}
	record, err := s.readRecord(b, stream, head.Generation)
	if err != nil || record.Handle != head {
		return Transaction{}, ErrStorage
	}
	return record, nil
}
func (s *DurableStore) putRecord(b *bolt.Bucket, record Transaction, head bool) error {
	if !validStoredTransaction(record) {
		return ErrStorage
	}
	h := record.Handle
	raw, err := seal(record, s.recordDomain(h.StreamSHA256, h.Generation))
	if err != nil {
		return err
	}
	if err = b.Put(generationKey(h.Generation), raw); err != nil {
		return err
	}
	if head {
		raw, err = seal(h, s.id+"/"+h.StreamSHA256+"/head")
		if err != nil {
			return err
		}
		return b.Put(headKey, raw)
	}
	return nil
}

// Opening performs a full consistency scan once. Mutations touch only a stream
// head and one generation, avoiding re-encoding all historical generations.
func (s *DurableStore) validateDatabase(tx *bolt.Tx) error {
	invalid := false
	for err := range tx.Check() {
		if err != nil {
			invalid = true
		}
	}
	if invalid {
		return ErrStorage
	}
	count := 0
	if err := tx.ForEach(func(name []byte, b *bolt.Bucket) error {
		count++
		if !bytes.Equal(name, metadataBucket) && !bytes.Equal(name, streamsBucket) {
			return ErrStorage
		}
		return nil
	}); err != nil || count != 2 {
		return ErrStorage
	}
	meta := tx.Bucket(metadataBucket)
	var identity diskIdentity
	if meta == nil || unseal(meta.Get(identityKey), "identity", &identity) != nil || identity != (diskIdentity{durableVersion, s.id}) {
		return ErrStorage
	}
	count = 0
	if err := meta.ForEach(func(k, v []byte) error {
		count++
		if !bytes.Equal(k, identityKey) || v == nil {
			return ErrStorage
		}
		return nil
	}); err != nil || count != 1 {
		return ErrStorage
	}
	return tx.Bucket(streamsBucket).ForEach(func(key, value []byte) error {
		stream := string(key)
		if !digestPattern.MatchString(stream) || value != nil {
			return ErrStorage
		}
		b := tx.Bucket(streamsBucket).Bucket(key)
		head, err := s.readHead(b, stream)
		if err != nil {
			return err
		}
		expected := uint64(1)
		var previous Transaction
		if err = b.ForEach(func(k, v []byte) error {
			if bytes.Equal(k, headKey) {
				return nil
			}
			if len(k) != 8 || v == nil || binary.BigEndian.Uint64(k) != expected {
				return ErrStorage
			}
			record, err := s.readRecord(b, stream, expected)
			if err != nil {
				return err
			}
			if expected > 1 && (previous.Unresolved || previous.Phase != identityv1.GenerationAccepted && previous.Phase != identityv1.GenerationRevoked) {
				return ErrStorage
			}
			previous = record
			expected++
			return nil
		}); err != nil || expected-1 != head.Handle.Generation || previous.Handle != head.Handle {
			return ErrStorage
		}
		return nil
	})
}
