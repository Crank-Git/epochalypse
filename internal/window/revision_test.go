package window

import (
	"testing"

	"github.com/Crank-Git/epochalypse/internal/installation"
	bolt "go.etcd.io/bbolt"
)

func TestRevisionRevealsWindowChangesOnly(t *testing.T) {
	s, err := Open(t.TempDir(), testSigner(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	before, err := s.Revision()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists([]byte(installation.CapsulesBucket))
		if err != nil {
			return err
		}
		return bucket.Put([]byte("private"), []byte(`{"version":1}`))
	}); err != nil {
		t.Fatal(err)
	}
	if after, err := s.Revision(); err != nil || after != before {
		t.Fatalf("a private write changes the public serial from %d to %d: %v", before, after, err)
	}
	if _, err := s.Create(validInput(), testNow); err != nil {
		t.Fatal(err)
	}
	if after, err := s.Revision(); err != nil || after <= before {
		t.Fatalf("a new window keeps the serial at %d: %v", after, err)
	}
}
