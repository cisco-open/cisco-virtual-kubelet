// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	identityv1 "github.com/cisco/virtual-kubelet-cisco/api/identity/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	bolt "go.etcd.io/bbolt"
)

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func durableFixture(t *testing.T) (*fixture, *Fake, *DurableStore, string) {
	t.Helper()
	path := filepath.Join(privateDir(t), "authority.db")
	s, err := CreateDurableStore(path, uid(100), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	f := newFixture(t)
	a := f.service(t)
	a.store = s
	return f, a, s, path
}
func reopenDurable(t *testing.T, a *Fake, s *DurableStore, path string) *DurableStore {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := OpenDurableStore(path, uid(100), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close() })
	a.store = next
	return next
}
func durableRecords(t *testing.T, s *DurableStore, stream string) []Transaction {
	t.Helper()
	records, err := s.Transactions(stream)
	if err != nil {
		t.Fatal(err)
	}
	return records
}
func durablePhase(t *testing.T, f *fixture, a *Fake, phase string) Handle {
	t.Helper()
	ctx := context.Background()
	h, err := a.Reserve(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if phase == "reserved" {
		return h
	}
	h, err = a.BeginSigning(ctx, f.request, h)
	if err != nil {
		t.Fatal(err)
	}
	switch phase {
	case "sign-requested":
		return h
	case "accepted":
		h, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
	case "uncertain":
		h, err = a.MarkUncertain(h)
	case "revoked":
		h, err = a.Revoke(h)
	default:
		t.Fatalf("unknown test phase %s", phase)
	}
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDurableReopenEveryTransition(t *testing.T) {
	ctx := context.Background()
	f, a, s, path := durableFixture(t)
	h, err := a.Reserve(ctx, f.request)
	if err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"begin", "accept", "next", "revoke-old", "uncertain", "revoke-uncertain"} {
		before := durableRecords(t, s, h.StreamSHA256)
		s = reopenDurable(t, a, s, path)
		if got := durableRecords(t, s, h.StreamSHA256); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s changed persisted state", next)
		}
		switch next {
		case "begin":
			h, err = a.BeginSigning(ctx, f.request, h)
		case "accept":
			h, err = a.SimulateAcceptance(ctx, f.request, h, f.result(t))
		case "next":
			f.nextBinding(t)
			h, err = a.Reserve(ctx, f.request)
		case "revoke-old":
			_, err = a.Revoke(before[0].Handle)
			if err == nil {
				h, err = a.BeginSigning(ctx, f.request, h)
			}
		case "uncertain":
			h, err = a.MarkUncertain(h)
		case "revoke-uncertain":
			h, err = a.Revoke(h)
		}
		if err != nil {
			t.Fatalf("%s: %v", next, err)
		}
	}
	s = reopenDurable(t, a, s, path)
	records := durableRecords(t, s, h.StreamSHA256)
	if len(records) != 2 || records[0].Phase != identityv1.GenerationRevoked || records[0].Unresolved || !records[1].Unresolved {
		t.Fatalf("lost generations: %#v", records)
	}
	f.nextBinding(t)
	if _, err = a.Reserve(ctx, f.request); !errors.Is(err, ErrFenced) {
		t.Fatalf("uncertainty lost on reopen: %v", err)
	}
	if credential, err := a.Issue(ctx, h); len(credential) != 0 || !errors.Is(err, workloadidentity.ErrUnavailable) {
		t.Fatal("durable store enabled issuance")
	}
}

// This helper deliberately exits without Close or deferred cleanup, exercising
// OS process restart rather than merely reconstructing an in-memory object.
func TestDurableSubprocess(t *testing.T) {
	mode := os.Getenv("CVK_AUTHORITY_DURABLE_HELPER")
	if mode == "" {
		return
	}
	path := os.Getenv("CVK_AUTHORITY_DURABLE_PATH")
	if mode == "lock" {
		if s, err := OpenDurableStore(path, uid(100), 100*time.Millisecond); !errors.Is(err, ErrLocked) {
			if s != nil {
				_ = s.Close()
			}
			t.Fatalf("second writer: %v", err)
		}
		os.Exit(0)
	}
	s, err := CreateDurableStore(path, uid(100), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	a := f.service(t)
	a.store = s
	_ = durablePhase(t, f, a, mode)
	os.Exit(0)
}
func subprocess(t *testing.T, mode, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDurableSubprocess$")
	cmd.Env = append(os.Environ(), "CVK_AUTHORITY_DURABLE_HELPER="+mode, "CVK_AUTHORITY_DURABLE_PATH="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("subprocess %s: %v: %s", mode, err, output)
	}
}
func TestDurableAbruptProcessExit(t *testing.T) {
	for _, phase := range []string{"reserved", "sign-requested", "accepted", "uncertain", "revoked"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(privateDir(t), "authority.db")
			subprocess(t, phase, path)
			s, err := OpenDurableStore(path, uid(100), 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			f := newFixture(t)
			a := f.service(t)
			a.store = s
			stream, _ := StreamSHA256(f.binding(t))
			records := durableRecords(t, s, stream)
			if len(records) != 1 || string(records[0].Phase) != phase {
				t.Fatalf("not durable: %#v", records)
			}
			if _, err = a.Reserve(context.Background(), f.request); err == nil {
				t.Fatal("replay accepted after process exit")
			}
			f.nextBinding(t)
			_, err = a.Reserve(context.Background(), f.request)
			if phase == "accepted" {
				if err != nil {
					t.Fatalf("known result did not retain high-water: %v", err)
				}
			} else if !errors.Is(err, ErrFenced) {
				t.Fatalf("lost phase fence: %v", err)
			}
		})
	}
}

func TestDurableProcessLockAndConcurrency(t *testing.T) {
	f, a, s, path := durableFixture(t)
	subprocess(t, "lock", path)
	if second, err := CreateDurableStore(path, uid(100), 100*time.Millisecond); second != nil || !errors.Is(err, ErrStorage) {
		t.Fatal("Create overwrote an existing store")
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	handles := make(chan Handle, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, err := a.Reserve(context.Background(), f.request)
			if err == nil {
				winners.Add(1)
				handles <- h
			} else if !errors.Is(err, ErrFenced) {
				t.Errorf("reserve: %v", err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("reservation winners: %d", winners.Load())
	}
	h := <-handles
	winners.Store(0)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next, err := a.BeginSigning(context.Background(), f.request, h)
			if err == nil {
				winners.Add(1)
				handles <- next
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("sign: %v", err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("signing winners: %d", winners.Load())
	}
	s = reopenDurable(t, a, s, path)
	if _, err := a.BeginSigning(context.Background(), f.request, h); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS after restart: %v", err)
	}
	if records := durableRecords(t, s, h.StreamSHA256); len(records) != 1 || !records[0].Unresolved {
		t.Fatal("lost signing fence")
	}
}

func TestDurableOpenFailsClosed(t *testing.T) {
	for _, kind := range []string{"missing", "deleted", "empty", "truncated", "truncated-pages", "garbage", "wrong-identity", "file-mode", "parent-mode", "file-symlink", "parent-symlink", "directory", "hard-link"} {
		t.Run(kind, func(t *testing.T) {
			f, a, s, path := durableFixture(t)
			_ = durablePhase(t, f, a, "sign-requested")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			id := uid(100)
			switch kind {
			case "missing":
				path = filepath.Join(filepath.Dir(path), "missing.db")
			case "deleted":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
			case "truncated":
				if err := os.Truncate(path, 17); err != nil {
					t.Fatal(err)
				}
			case "truncated-pages":
				if err := os.Truncate(path, 8192); err != nil {
					t.Fatal(err)
				}
			case "garbage":
				if err := os.WriteFile(path, make([]byte, 8192), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong-identity":
				id = uid(101)
			case "file-mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "parent-mode":
				if err := os.Chmod(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
			case "file-symlink":
				link := filepath.Join(filepath.Dir(path), "link.db")
				if err := os.Symlink(path, link); err != nil {
					t.Fatal(err)
				}
				path = link
			case "parent-symlink":
				link := filepath.Join(t.TempDir(), "linked")
				if err := os.Symlink(filepath.Dir(path), link); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(link, "authority.db")
			case "directory":
				path = filepath.Dir(path)
			case "hard-link":
				if err := os.Link(path, filepath.Join(filepath.Dir(path), "alias.db")); err != nil {
					t.Fatal(err)
				}
			}
			if opened, err := OpenDurableStore(path, id, 100*time.Millisecond); opened != nil || !errors.Is(err, ErrStorage) {
				if opened != nil {
					_ = opened.Close()
				}
				t.Fatalf("%s allowed: %v", kind, err)
			}
			if kind == "missing" || kind == "deleted" {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("Open recreated a missing store")
				}
			}
		})
	}
	for _, timeout := range []time.Duration{0, -time.Second, 6 * time.Second} {
		if s, err := CreateDurableStore(filepath.Join(t.TempDir(), "invalid.db"), uid(100), timeout); s != nil || !errors.Is(err, ErrStorage) {
			t.Fatal("unbounded lock timeout accepted")
		}
	}
}

func TestDurableCorruptStateRejected(t *testing.T) {
	for _, kind := range []string{"schema", "unknown-field", "checksum", "phase", "lost-fence", "head", "gap", "extra-bucket"} {
		t.Run(kind, func(t *testing.T) {
			f, a, s, path := durableFixture(t)
			h := durablePhase(t, f, a, "sign-requested")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			err = db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(streamsBucket).Bucket([]byte(h.StreamSHA256))
				switch kind {
				case "schema":
					raw, _ := seal(diskIdentity{durableVersion + 1, uid(100)}, "identity")
					return tx.Bucket(metadataBucket).Put(identityKey, raw)
				case "unknown-field":
					raw := append([]byte(nil), b.Get(generationKey(1))...)
					raw = append(raw[:len(raw)-1], []byte(`,"Unexpected":true}`)...)
					return b.Put(generationKey(1), raw)
				case "checksum":
					raw := append([]byte(nil), b.Get(generationKey(1))...)
					raw[len(raw)-4] ^= 1
					return b.Put(generationKey(1), raw)
				case "phase", "lost-fence":
					record, e := s.readRecord(b, h.StreamSHA256, 1)
					if e != nil {
						return e
					}
					if kind == "phase" {
						record.Phase = "invented"
					} else {
						record.Unresolved = false
					}
					raw, _ := seal(record, s.recordDomain(h.StreamSHA256, 1))
					return b.Put(generationKey(1), raw)
				case "head":
					return b.Delete(headKey)
				case "gap":
					return b.Delete(generationKey(1))
				case "extra-bucket":
					_, e := tx.CreateBucket([]byte("unknown"))
					return e
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if opened, err := OpenDurableStore(path, uid(100), 100*time.Millisecond); opened != nil || !errors.Is(err, ErrStorage) {
				if opened != nil {
					_ = opened.Close()
				}
				t.Fatalf("corruption allowed: %v", err)
			}
		})
	}
}

func TestDurableAmbiguousCommitPoisonsUntilReopen(t *testing.T) {
	for _, operation := range []string{"reserve", "begin", "accept", "uncertain", "revoke"} {
		for _, committed := range []bool{false, true} {
			t.Run(operation+map[bool]string{false: "-before-commit", true: "-after-commit"}[committed], func(t *testing.T) {
				f, a, s, path := durableFixture(t)
				var h Handle
				if operation == "begin" {
					h = durablePhase(t, f, a, "reserved")
				} else if operation != "reserve" {
					h = durablePhase(t, f, a, "sign-requested")
				}
				s.commit = func(tx *bolt.Tx) error {
					if committed {
						if err := tx.Commit(); err != nil {
							return err
						}
					}
					return errors.New("synthetic ambiguous IO error")
				}
				var got Handle
				var err error
				switch operation {
				case "reserve":
					got, err = a.Reserve(context.Background(), f.request)
				case "begin":
					got, err = a.BeginSigning(context.Background(), f.request, h)
				case "accept":
					got, err = a.SimulateAcceptance(context.Background(), f.request, h, f.result(t))
				case "uncertain":
					got, err = a.MarkUncertain(h)
				case "revoke":
					got, err = a.Revoke(h)
				}
				if got != (Handle{}) || !errors.Is(err, ErrStorage) {
					t.Fatalf("commit error returned permission: %#v %v", got, err)
				}
				stream, _ := StreamSHA256(f.binding(t))
				if _, err = s.Transactions(stream); !errors.Is(err, ErrStorage) {
					t.Fatal("poisoned reader used state")
				}
				if _, err = a.Reserve(context.Background(), f.request); !errors.Is(err, ErrStorage) {
					t.Fatal("poisoned writer retried")
				}
				s = reopenDurable(t, a, s, path)
				records := durableRecords(t, s, stream)
				if operation == "reserve" && !committed {
					if len(records) != 0 {
						t.Fatal("uncommitted reservation persisted")
					}
					return
				}
				if len(records) != 1 {
					t.Fatalf("lost state: %#v", records)
				}
				if operation == "accept" && committed {
					if records[0].Phase != identityv1.GenerationAccepted || records[0].Unresolved || records[0].Result != f.result(t) {
						t.Fatal("known result was fabricated or lost")
					}
					f.nextBinding(t)
					if _, err = a.Reserve(context.Background(), f.request); err != nil {
						t.Fatalf("known result blocked fresh authorization: %v", err)
					}
				} else if operation != "reserve" && !(operation == "begin" && !committed) {
					if !records[0].Unresolved {
						t.Fatal("unknown outcome released")
					}
					f.nextBinding(t)
					if _, err = a.Reserve(context.Background(), f.request); !errors.Is(err, ErrFenced) {
						t.Fatalf("unknown outcome retried: %v", err)
					}
				}
			})
		}
	}
}

func TestDurableLateCommitReturnsNoPermission(t *testing.T) {
	for _, operation := range []string{"reserve", "begin", "accept", "short-result"} {
		t.Run(operation, func(t *testing.T) {
			f, a, s, path := durableFixture(t)
			var h Handle
			if operation == "begin" {
				h = durablePhase(t, f, a, "reserved")
			} else if operation == "accept" || operation == "short-result" {
				h = durablePhase(t, f, a, "sign-requested")
			}
			result := f.result(t)
			delay := MaxSnapshotAge
			if operation == "short-result" {
				result.NotAfter = f.now.Add(time.Second).Unix()
				delay = time.Second
			}
			s.commit = func(tx *bolt.Tx) error {
				if err := tx.Commit(); err != nil {
					return err
				}
				f.now = f.now.Add(delay)
				return nil
			}
			var got Handle
			var err error
			switch operation {
			case "reserve":
				got, err = a.Reserve(context.Background(), f.request)
			case "begin":
				got, err = a.BeginSigning(context.Background(), f.request, h)
			default:
				got, err = a.SimulateAcceptance(context.Background(), f.request, h, result)
			}
			if got != (Handle{}) || !errors.Is(err, ErrDenied) {
				t.Fatalf("late commit granted permission: %#v %v", got, err)
			}
			s = reopenDurable(t, a, s, path)
			stream, _ := StreamSHA256(f.binding(t))
			records := durableRecords(t, s, stream)
			if len(records) != 1 {
				t.Fatal("late commit erased spent generation")
			}
			if operation == "accept" || operation == "short-result" {
				if records[0].Phase != identityv1.GenerationAccepted || records[0].Result != result {
					t.Fatal("known result differs after late acknowledgment")
				}
			} else if operation == "begin" && !records[0].Unresolved {
				t.Fatal("late signing lost uncertainty")
			}
			if credential, err := a.Issue(context.Background(), records[0].Handle); len(credential) != 0 || !errors.Is(err, workloadidentity.ErrUnavailable) {
				t.Fatal("known result authorized delivery")
			}
		})
	}
}

func TestDurableExpiryWhileWaitingForWriter(t *testing.T) {
	f, a, s, _ := durableFixture(t)
	authorized, err := a.authorize(context.Background(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(f.now.UnixNano())
	s.mu.Lock()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := s.reserve(authorized, func() time.Time { return time.Unix(0, clock.Load()) })
		done <- err
	}()
	<-started
	clock.Store(f.now.Add(MaxSnapshotAge).UnixNano())
	s.mu.Unlock()
	if err = <-done; !errors.Is(err, ErrDenied) {
		t.Fatalf("expired writer authorized: %v", err)
	}
	stream, _ := StreamSHA256(f.binding(t))
	if records := durableRecords(t, s, stream); len(records) != 0 {
		t.Fatal("expired reservation mutated state")
	}
}

func TestDurablePathReplacementPoisonsWriter(t *testing.T) {
	f, a, s, path := durableFixture(t)
	h := durablePhase(t, f, a, "reserved")
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.BeginSigning(context.Background(), f.request, h); !errors.Is(err, ErrStorage) {
		t.Fatalf("replaced path trusted: %v", err)
	}
	if _, err := s.Transactions(h.StreamSHA256); !errors.Is(err, ErrStorage) {
		t.Fatal("poisoned state used")
	}
}

func TestDurableCancellationAtWriterBoundary(t *testing.T) {
	for _, stage := range []string{"waiting", "committing"} {
		t.Run(stage, func(t *testing.T) {
			f, a, s, _ := durableFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			authorized, err := a.authorize(ctx, f.request)
			if err != nil {
				t.Fatal(err)
			}
			var h Handle
			if stage == "waiting" {
				s.mu.Lock()
				started := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					close(started)
					var err error
					h, err = s.reserve(authorized, func() time.Time { return f.now })
					done <- err
				}()
				<-started
				cancel()
				s.mu.Unlock()
				err = <-done
			} else {
				s.commit = func(tx *bolt.Tx) error {
					if err := tx.Commit(); err != nil {
						return err
					}
					cancel()
					return nil
				}
				h, err = s.reserve(authorized, func() time.Time { return f.now })
			}
			if h != (Handle{}) || !errors.Is(err, ErrDenied) {
				t.Fatalf("canceled operation returned permission: %#v %v", h, err)
			}
			stream, _ := StreamSHA256(f.binding(t))
			records := durableRecords(t, s, stream)
			if stage == "waiting" && len(records) != 0 || stage == "committing" && (len(records) != 1 || records[0].Phase != identityv1.GenerationReserved) {
				t.Fatal("incorrect canceled transaction retention")
			}
		})
	}
}

func TestDurableReopenRetainsExactAuthorizationBindings(t *testing.T) {
	for _, kind := range []string{"binding-uid", "worker-owner", "worker-revision", "csr-key", "runtime"} {
		t.Run(kind, func(t *testing.T) {
			f, a, s, path := durableFixture(t)
			h := durablePhase(t, f, a, "reserved")
			s = reopenDurable(t, a, s, path)
			switch kind {
			case "binding-uid":
				f.snapshot.Binding.UID = meta("unused", 200).UID
				f.request.Binding.UID = f.snapshot.Binding.UID
			case "worker-owner":
				f.caller.Identity.OwnerUID = uid(201)
				f.snapshot.CurrentWorker = f.caller.Identity
			case "worker-revision":
				f.caller.Identity.Revision = "sha256:" + digest("9")
				f.snapshot.CurrentWorker = f.caller.Identity
			case "csr-key":
				other := newFixture(t)
				b := f.binding(t)
				f.request.CSRDER = other.request.CSRDER
				setCSRBinding(&b, f.request.CSRDER)
				f.setBinding(t, b)
			case "runtime":
				b := f.binding(t)
				b.RuntimeIncarnation = "new-runtime"
				f.snapshot.Evidence.RuntimeIncarnation = b.RuntimeIncarnation
				f.setBinding(t, b)
			}
			if _, err := a.authorize(context.Background(), f.request); err != nil {
				t.Fatalf("replacement fixture must be independently authorized: %v", err)
			}
			if _, err := a.BeginSigning(context.Background(), f.request, h); !errors.Is(err, ErrConflict) {
				t.Fatalf("restarted store lost exact %s binding: %v", kind, err)
			}
			if records := durableRecords(t, s, h.StreamSHA256); len(records) != 1 || records[0].Handle != h || records[0].Phase != identityv1.GenerationReserved {
				t.Fatal("replacement mutated original reservation")
			}
		})
	}
}
