// Package boltstore is the controller-owned persistent key/value store.
//
// The controller is the only writer.  Catalog and instance state are stored
// as JSON documents in separate buckets, which keeps the existing domain
// models while giving atomic bbolt transactions and a single file to back up.
package boltstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketCatalog = []byte("catalog")
	bucketState   = []byte("state")
	keyCurrent    = []byte("current")
)

// Store wraps a bbolt database.
type Store struct {
	db   *bolt.DB
	path string
}

// Open opens (or creates) the controller database.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("boltstore: empty path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open controller database %s: %w", path, err)
	}
	return &Store{db: db, path: path}, nil
}

// Path returns the database path.
func (s *Store) Path() string { return s.path }

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// LoadCatalog returns the catalog JSON, or nil when it does not exist.
func (s *Store) LoadCatalog() ([]byte, error) { return s.load(bucketCatalog) }

// SaveCatalog stores the catalog JSON atomically.
func (s *Store) SaveCatalog(data []byte) error { return s.save(bucketCatalog, data) }

// LoadState returns the state JSON, or nil when it does not exist.
func (s *Store) LoadState() ([]byte, error) { return s.load(bucketState) }

// SaveState stores the state JSON atomically.
func (s *Store) SaveState(data []byte) error { return s.save(bucketState, data) }

func (s *Store) load(bucket []byte) ([]byte, error) {
	var out []byte
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		if b == nil {
			return nil
		}
		value := b.Get(keyCurrent)
		if value != nil {
			out = append([]byte(nil), value...)
		}
		return nil
	})
	return out, err
}

func (s *Store) save(bucket, data []byte) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucket)
		if err != nil {
			return err
		}
		return b.Put(keyCurrent, data)
	})
}
