// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	bolt "go.etcd.io/bbolt"
)

var ErrStorage = errors.New("WorkloadIdentityStorageUnavailable: persistent store is unavailable")
var ErrLocked = errors.New("WorkloadIdentityStorageLocked: exclusive writer is unavailable")
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DurableStore qualifies one local authority on a trusted filesystem. It is not
// an HA ledger: NFS, malicious filesystem administrators, copied/rolled-back
// backups and lost disks are outside this model. No issuer or runtime uses it.
// Its exclusive file lock lasts until Close; sync is never disabled. A failed
// write poisons the instance until Close and a complete existing-store reopen.
type DurableStore struct {
	mu           sync.Mutex
	db           *bolt.DB
	id, path     string
	file, parent os.FileInfo
	poisoned     bool
	// Unexported commit seam permits testing ambiguous before/after-write errors.
	commit func(*bolt.Tx) error
}

func validUUID(id string) bool {
	return uuidPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

// CreateDurableStore exclusively creates a NEW file. The existing direct parent
// must be a non-symlink private 0700 directory owned by the effective user;
// ancestors must also be trusted. StoreID must be a separately
// retained UUID; it is required again on Open. Failed creation is never erased.
func CreateDurableStore(path, storeID string, lockTimeout time.Duration) (*DurableStore, error) {
	return openDurable(path, storeID, lockTimeout, true)
}

// OpenDurableStore opens only an existing, nonempty 0600 regular file. Missing,
// truncated, mismatched and unsupported stores require operator investigation;
// Open never creates, migrates, truncates or resets an existing store.
func OpenDurableStore(path, storeID string, lockTimeout time.Duration) (*DurableStore, error) {
	return openDurable(path, storeID, lockTimeout, false)
}

func openDurable(path, id string, timeout time.Duration, create bool) (store *DurableStore, err error) {
	if !validUUID(id) || timeout <= 0 || timeout > 5*time.Second {
		return nil, ErrStorage
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, ErrStorage
	}
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil || !parent.IsDir() || !privateOwned(parent, 0700) {
		return nil, ErrStorage
	}
	s := &DurableStore{id: id, path: path, parent: parent}
	defer func() {
		if recover() != nil {
			store = nil
			err = ErrStorage
		}
		if err != nil && s.db != nil {
			_ = s.db.Close()
		}
	}()
	options := &bolt.Options{Timeout: timeout, OpenFile: func(name string, _ int, _ os.FileMode) (*os.File, error) {
		flags := os.O_RDWR | noFollowFlag()
		var prior os.FileInfo
		if create {
			flags |= os.O_CREATE | os.O_EXCL
		} else {
			var e error
			prior, e = os.Lstat(name)
			if e != nil || !prior.Mode().IsRegular() || !privateOwned(prior, 0600) || prior.Size() < 8192 {
				return nil, ErrStorage
			}
		}
		f, e := os.OpenFile(name, flags, 0600)
		if e != nil {
			return nil, ErrStorage
		}
		info, e := f.Stat()
		current, le := os.Lstat(name)
		if e != nil || le != nil || !info.Mode().IsRegular() || !privateOwned(info, 0600) || !os.SameFile(info, current) || current.Mode()&os.ModeSymlink != 0 || prior != nil && !os.SameFile(prior, info) {
			_ = f.Close()
			return nil, ErrStorage
		}
		s.file = info
		return f, nil
	}}
	if !create {
		// Read-only opening does not preload the freelist. Check the committed
		// high-water size before any traversal of possibly truncated mmap pages.
		// The writer open below reacquires its exclusive lock and rechecks paths;
		// the trusted filesystem must not be modified behind the lock protocol.
		options.ReadOnly = true
		s.db, err = bolt.Open(path, 0600, options)
		if err != nil {
			if errors.Is(err, bolt.ErrTimeout) {
				return nil, ErrLocked
			}
			return nil, ErrStorage
		}
		err = s.db.View(func(tx *bolt.Tx) error {
			if tx.Size() < 8192 || tx.Size() > s.file.Size() {
				return ErrStorage
			}
			// Validate identity/schema before a writable bbolt open could perform
			// any native format housekeeping on an unrelated existing database.
			return s.validateDatabase(tx)
		})
		closeErr := s.db.Close()
		s.db = nil
		if err != nil || closeErr != nil {
			return nil, ErrStorage
		}
		options.ReadOnly = false
	}
	s.db, err = bolt.Open(path, 0600, options)
	if err != nil {
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, ErrLocked
		}
		return nil, ErrStorage
	}
	if !s.samePath() {
		return nil, ErrStorage
	}
	if create {
		err = s.db.Update(func(tx *bolt.Tx) error {
			meta, e := tx.CreateBucket(metadataBucket)
			if e != nil {
				return e
			}
			if _, e = tx.CreateBucket(streamsBucket); e != nil {
				return e
			}
			raw, e := seal(diskIdentity{durableVersion, id}, "identity")
			if e != nil {
				return e
			}
			return meta.Put(identityKey, raw)
		})
		if err == nil {
			var dir *os.File
			dir, err = os.Open(filepath.Dir(path))
			if err == nil {
				err = dir.Sync()
				closeErr := dir.Close()
				if err == nil {
					err = closeErr
				}
			}
		}
		if err != nil {
			return nil, ErrStorage
		}
	}
	if err = s.db.View(s.validateDatabase); err != nil {
		return nil, ErrStorage
	}
	return s, nil
}

func (s *DurableStore) initialized() bool { return s != nil }
func (s *DurableStore) samePath() bool {
	file, err := os.Lstat(s.path)
	if err != nil || !file.Mode().IsRegular() || !privateOwned(file, 0600) || !os.SameFile(file, s.file) {
		return false
	}
	parent, err := os.Lstat(filepath.Dir(s.path))
	return err == nil && parent.IsDir() && privateOwned(parent, 0700) && os.SameFile(parent, s.parent)
}
func (s *DurableStore) usable() bool { return s.db != nil && !s.poisoned && s.samePath() }

func (s *DurableStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	if err != nil {
		return ErrStorage
	}
	return nil
}

type transition func(*bolt.Tx) (Transaction, bool, error)

// Commit completes before any successful handle leaves the store. A deadline
// is checked after waiting for the writer, immediately before commit, and after
// fsync. A late commit cannot return signing permission. Accepted records mean
// an exact, bounded issuer result was known, not permission to deliver it now.
// After an ambiguous acceptance commit, reopening can find sign-requested or
// accepted. Only the former has an unknown issuer outcome and remains fenced.
func (s *DurableStore) mutate(a *authorized, now func() time.Time, change transition) (Handle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.usable() {
		s.poisoned = true
		return Handle{}, ErrStorage
	}
	if a != nil && !a.validAt(now()) {
		return Handle{}, ErrDenied
	}
	tx, err := s.db.Begin(true)
	if err != nil {
		s.poisoned = true
		return Handle{}, ErrStorage
	}
	defer tx.Rollback() // Commit closes the transaction; rollback then has no effect.
	record, head, decision := change(tx)
	if decision != nil && record == (Transaction{}) {
		if decision == ErrStorage {
			s.poisoned = true
		}
		return Handle{}, decision
	}
	if a != nil && !a.validAt(now()) {
		return Handle{}, ErrDenied
	}
	streams := tx.Bucket(streamsBucket)
	b, err := streams.CreateBucketIfNotExists([]byte(record.Handle.StreamSHA256))
	if err == nil {
		err = s.putRecord(b, record, head)
	}
	if err != nil {
		s.poisoned = true
		return Handle{}, ErrStorage
	}
	if !validCommit(a, record, now) {
		return Handle{}, ErrDenied
	}
	commit := s.commit
	if commit == nil {
		commit = (*bolt.Tx).Commit
	}
	if err = commit(tx); err != nil {
		s.poisoned = true
		return Handle{}, ErrStorage
	}
	if !validCommit(a, record, now) {
		return Handle{}, ErrDenied
	}
	if decision != nil {
		return Handle{}, decision
	}
	return record.Handle, nil
}

func validCommit(a *authorized, record Transaction, now func() time.Time) bool {
	if a == nil {
		return true
	}
	at := now()
	return a.validAt(at) && (record.Phase != identityv1.GenerationAccepted || at.Unix() < record.Result.NotAfter)
}

func (s *DurableStore) reserve(a authorized, now func() time.Time) (Handle, error) {
	stream, err := StreamSHA256(a.binding)
	if err != nil {
		return Handle{}, err
	}
	return s.mutate(&a, now, func(tx *bolt.Tx) (Transaction, bool, error) {
		var last *Transaction
		if b := tx.Bucket(streamsBucket).Bucket([]byte(stream)); b != nil {
			record, e := s.readHead(b, stream)
			if e != nil {
				return Transaction{}, false, e
			}
			last = &record
		}
		record, e := reserveTransition(stream, last, a, now())
		return record, true, e
	})
}

func (s *DurableStore) update(h Handle, a *authorized, now func() time.Time, historical bool, change func(*Transaction) (Handle, error)) (Handle, error) {
	return s.mutate(a, now, func(tx *bolt.Tx) (Transaction, bool, error) {
		if !validHandle(h) {
			return Transaction{}, false, ErrConflict
		}
		b := tx.Bucket(streamsBucket).Bucket([]byte(h.StreamSHA256))
		if b == nil {
			return Transaction{}, false, ErrConflict
		}
		last, err := s.readHead(b, h.StreamSHA256)
		if err != nil {
			return Transaction{}, false, err
		}
		if h.Generation > last.Handle.Generation || !historical && h.Generation != last.Handle.Generation {
			return Transaction{}, false, ErrConflict
		}
		record, err := s.readRecord(b, h.StreamSHA256, h.Generation)
		if err != nil {
			return Transaction{}, false, err
		}
		if record.Handle != h || h.Revision == math.MaxUint64 {
			return Transaction{}, false, ErrConflict
		}
		before := record
		_, err = change(&record)
		if err != nil && record == before {
			return Transaction{}, false, err
		}
		return record, h.Generation == last.Handle.Generation, err
	})
}
func (s *DurableStore) begin(h Handle, a authorized, now func() time.Time) (Handle, error) {
	return s.update(h, &a, now, false, func(tx *Transaction) (Handle, error) { return beginTransition(tx, a, now()) })
}
func (s *DurableStore) accept(h Handle, a authorized, r FakeResult, now func() time.Time) (Handle, error) {
	return s.update(h, &a, now, false, func(tx *Transaction) (Handle, error) { return acceptTransition(tx, a, r, now()) })
}
func (s *DurableStore) markUncertain(h Handle) (Handle, error) {
	return s.update(h, nil, nil, false, uncertainTransition)
}
func (s *DurableStore) revoke(h Handle) (Handle, error) {
	return s.update(h, nil, nil, true, revokeTransition)
}

// Transactions is a read-only audit view. Storage errors never look like an
// empty/new stream; returned values contain no credential or private key.
func (s *DurableStore) Transactions(stream string) ([]Transaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.usable() {
		s.poisoned = true
		return nil, ErrStorage
	}
	if !digestPattern.MatchString(stream) {
		return nil, ErrDenied
	}
	var records []Transaction
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(streamsBucket).Bucket([]byte(stream))
		if b == nil {
			return nil
		}
		head, e := s.readHead(b, stream)
		if e != nil {
			return e
		}
		for generation := uint64(1); generation <= head.Handle.Generation; generation++ {
			record, e := s.readRecord(b, stream, generation)
			if e != nil {
				return e
			}
			records = append(records, record)
		}
		return nil
	})
	if err != nil {
		s.poisoned = true
		return nil, ErrStorage
	}
	return records, nil
}
