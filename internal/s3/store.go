// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// A store keeps what the service holds: object bytes as blobs, and the
// metadata of buckets, keys and uploads as records. The service's maps are
// the truth while it runs; a store makes them outlive it.
//
// memStore keeps nothing beyond the process. diskStore writes every change
// before the request that made it is answered, each file by a temporary
// file and a rename, so a crash leaves the old record or the new one and
// never half of either.
//
// No path is ever made of a request's text. A blob is named by a random
// id; a key's record by the SHA-256 of the key; an upload's by its id, which
// the service generated and checks; a bucket's directory by its name, which
// createBucket has checked against bucketNameRE (no slash, never "." or
// ".."). So no key, however crafted, names a file outside the data directory.
type store interface {
	// putBlob stores data and returns its id.
	putBlob(data []byte) (string, error)
	// blob returns the bytes of a blob.
	blob(id string) ([]byte, error)
	// removeBlob deletes a blob; an unknown id is not an error.
	removeBlob(id string)

	saveBucket(b *bucket) error
	removeBucket(name string) error
	// saveKey writes a key's versions, or deletes its record when it has none.
	saveKey(bucket string, k *objectKey) error
	saveUpload(bucket string, u *upload) error
	removeUpload(bucket, id string) error

	// load returns every bucket the store holds, with its keys and uploads.
	load() (map[string]*bucket, error)
	// wipe discards everything the store holds.
	wipe() error
}

// newBlobID is a fresh random blob id: 32 hex digits.
func newBlobID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand never fails on supported platforms
	return hex.EncodeToString(b)
}

var (
	blobIDRE   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	uploadIDRE = regexp.MustCompile(`^[a-z0-9]{32}$`)
)

// ---- in memory ----

type memStore struct {
	blobs map[string][]byte
	mu    sync.RWMutex
}

func newMemStore() *memStore { return &memStore{blobs: map[string][]byte{}} }

func (m *memStore) putBlob(data []byte) (string, error) {
	id := newBlobID()
	m.mu.Lock()
	m.blobs[id] = data
	m.mu.Unlock()
	return id, nil
}

func (m *memStore) blob(id string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.blobs[id]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return b, nil
}

func (m *memStore) removeBlob(id string) {
	m.mu.Lock()
	delete(m.blobs, id)
	m.mu.Unlock()
}

func (*memStore) saveBucket(*bucket) error          { return nil }
func (*memStore) removeBucket(string) error         { return nil }
func (*memStore) saveKey(string, *objectKey) error  { return nil }
func (*memStore) saveUpload(string, *upload) error  { return nil }
func (*memStore) removeUpload(string, string) error { return nil }

func (*memStore) load() (map[string]*bucket, error) { return map[string]*bucket{}, nil }

func (m *memStore) wipe() error {
	m.mu.Lock()
	m.blobs = map[string][]byte{}
	m.mu.Unlock()
	return nil
}

// ---- on disk ----
//
//	<dir>/blobs/<id>                       object and part bytes
//	<dir>/buckets/<name>/bucket.json       region, creation, configuration
//	<dir>/buckets/<name>/keys/<sha256>.json a key and its versions
//	<dir>/buckets/<name>/uploads/<id>.json a multipart upload and its parts
//	<dir>/tmp/                             files being written
type diskStore struct{ dir string }

// openDiskStore makes (or reopens) a data directory.
func openDiskStore(dir string) (*diskStore, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	d := &diskStore{dir: abs}
	// A file left in tmp is a write that never finished; its rename never
	// happened, so nothing refers to it.
	if err := os.RemoveAll(d.path("tmp")); err != nil {
		return nil, err
	}
	for _, sub := range []string{"blobs", "buckets", "tmp"} {
		if err := os.MkdirAll(d.path(sub), 0o750); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *diskStore) path(parts ...string) string {
	return filepath.Join(append([]string{d.dir}, parts...)...)
}

// bucketDir is a bucket's directory. Names come from the service's maps,
// all checked by createBucket or load; the check here is belt and braces.
func (d *diskStore) bucketDir(name string) (string, error) {
	if !bucketNameRE.MatchString(name) || filepath.Base(name) != name {
		return "", fmt.Errorf("s3 store: bucket name %q cannot be a directory", name)
	}
	return d.path("buckets", name), nil
}

func keyFile(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ".json"
}

// writeAtomic writes data to path through a temporary file and a rename.
func (d *diskStore) writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(d.path("tmp"), "w-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	// tmp is the store's own temp file; every path passed here is built from
	// validated names and hashes (see bucketDir, keyFile), so none escapes.
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o750) //nolint:gosec // see above
	}
	if err == nil {
		err = os.Rename(tmp, path) //nolint:gosec // see above
	}
	if err != nil {
		_ = os.Remove(tmp) //nolint:errcheck,gosec // reporting the write's error; see above
	}
	return err
}

func (d *diskStore) putBlob(data []byte) (string, error) {
	id := newBlobID()
	return id, d.writeAtomic(d.path("blobs", id), data)
}

func (d *diskStore) blob(id string) ([]byte, error) {
	if !blobIDRE.MatchString(id) {
		return nil, fs.ErrNotExist
	}
	return os.ReadFile(d.path("blobs", id))
}

func (d *diskStore) removeBlob(id string) {
	if blobIDRE.MatchString(id) {
		_ = os.Remove(d.path("blobs", id)) //nolint:errcheck // an orphaned blob costs space, not correctness
	}
}

// bucketRecord is bucket.json.
type bucketRecord struct {
	Subresources map[string][]byte `json:"subresources,omitempty"`
	Name         string            `json:"name"`
	Region       string            `json:"region"`
	Created      string            `json:"created"`
	Versioning   string            `json:"versioning,omitempty"`
}

func (d *diskStore) saveBucket(b *bucket) error {
	dir, err := d.bucketDir(b.name)
	if err != nil {
		return err
	}
	data, err := json.Marshal(bucketRecord{
		Name: b.name, Region: b.region, Created: isoTime(b.created),
		Versioning: b.versioning, Subresources: b.subresources,
	})
	if err != nil {
		return err
	}
	return d.writeAtomic(filepath.Join(dir, "bucket.json"), data)
}

func (d *diskStore) removeBucket(name string) error {
	dir, err := d.bucketDir(name)
	if err != nil {
		return err
	}
	// Renamed away first, so a crash mid-delete never leaves half a bucket
	// that load would read back.
	gone := d.path("tmp", "rm-"+newBlobID())
	if err := os.Rename(dir, gone); err != nil {
		return err
	}
	return os.RemoveAll(gone)
}

func (d *diskStore) saveKey(bucketName string, k *objectKey) error {
	dir, err := d.bucketDir(bucketName)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "keys", keyFile(k.Key))
	if len(k.Versions) == 0 {
		//nolint:gosec // the file name is a SHA-256 of the key and the bucket name is validated: no traversal
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return rerr
		}
		return nil
	}
	data, err := json.Marshal(k)
	if err != nil {
		return err
	}
	return d.writeAtomic(path, data)
}

func (d *diskStore) saveUpload(bucketName string, u *upload) error {
	dir, err := d.bucketDir(bucketName)
	if err != nil {
		return err
	}
	if !uploadIDRE.MatchString(u.ID) {
		return fmt.Errorf("s3 store: upload id %q cannot be a file name", u.ID)
	}
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return d.writeAtomic(filepath.Join(dir, "uploads", u.ID+".json"), data)
}

func (d *diskStore) removeUpload(bucketName, id string) error {
	dir, err := d.bucketDir(bucketName)
	if err != nil {
		return err
	}
	if !uploadIDRE.MatchString(id) {
		return nil
	}
	if err := os.Remove(filepath.Join(dir, "uploads", id+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *diskStore) load() (map[string]*bucket, error) {
	out := map[string]*bucket{}
	entries, err := os.ReadDir(d.path("buckets"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || !bucketNameRE.MatchString(e.Name()) {
			continue
		}
		b, err := d.loadBucket(e.Name())
		if err != nil {
			return nil, fmt.Errorf("s3 store: bucket %s: %w", e.Name(), err)
		}
		out[b.name] = b
	}
	return out, nil
}

func (d *diskStore) loadBucket(name string) (*bucket, error) {
	dir := d.path("buckets", name)
	//nolint:gosec // name is a directory entry of the store's own
	raw, err := os.ReadFile(filepath.Join(dir, "bucket.json"))
	if err != nil {
		return nil, err
	}
	var rec bucketRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if rec.Name != name {
		return nil, fmt.Errorf("bucket.json names %q", rec.Name)
	}
	b := newBucket(name, rec.Region, parseISOTime(rec.Created))
	b.versioning = rec.Versioning
	if rec.Subresources != nil {
		b.subresources = rec.Subresources
	}
	if err := readRecords(filepath.Join(dir, "keys"), func(raw []byte) error {
		var k objectKey
		if err := json.Unmarshal(raw, &k); err != nil {
			return err
		}
		if len(k.Versions) > 0 {
			b.keys[k.Key] = &k
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := readRecords(filepath.Join(dir, "uploads"), func(raw []byte) error {
		var u upload
		if err := json.Unmarshal(raw, &u); err != nil {
			return err
		}
		if u.Parts == nil {
			u.Parts = map[int]*part{}
		}
		b.uploads[u.ID] = &u
		return nil
	}); err != nil {
		return nil, err
	}
	return b, nil
}

// readRecords calls fn with every .json file in dir; a missing dir has none.
func readRecords(dir string, fn func([]byte) error) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // a directory entry of the store's own
		if err != nil {
			return err
		}
		if err := fn(raw); err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
	}
	return nil
}

func (d *diskStore) wipe() error {
	for _, sub := range []string{"blobs", "buckets"} {
		gone := d.path("tmp", "rm-"+newBlobID())
		if err := os.Rename(d.path(sub), gone); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.RemoveAll(gone); err != nil {
			return err
		}
		if err := os.MkdirAll(d.path(sub), 0o750); err != nil {
			return err
		}
	}
	return nil
}
