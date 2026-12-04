// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package artifact stores and serves the SHA-pinned repository tarballs that
// source-controller produces and agent jobs fetch. Paths embed a 128-bit
// random id, so a URL is unguessable by other workloads that can reach the
// serving port; the fetching init container verifies the sha256 digest
// end-to-end. The store is plain files with an in-memory index.
//
// A repository tarball is stored once per source ref (the repository URL and
// commit SHA) and shared by every owner (Repository object) pinned to that
// ref: findings on the same repository at the same head cost one download.
// The file is removed when its last owner lets go. Tarballs are reproducible
// (a restart re-fetches them), so their index is not persisted.
// Content-addressed workspace blobs (blob.go) are not reproducible, so their
// index is rebuilt from disk at startup.
package artifact

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrTarballTooLarge means a repository tarball exceeded the cap Put was
// given; nothing was stored.
var ErrTarballTooLarge = errors.New("artifact: tarball too large")

// Info describes one stored artifact.
type Info struct {
	// URL the artifact is served at.
	URL string
	// Digest is the hex sha256 of the tarball.
	Digest string
	// Size in bytes.
	Size int64
	// FetchedAt is when the tarball was stored, by whichever owner fetched
	// it first.
	FetchedAt time.Time
}

// tarball is one stored repository tarball and the owners sharing it.
type tarball struct {
	id        string
	path      string
	ref       string
	digest    string
	size      int64
	fetchedAt time.Time
	owners    map[string]struct{}
}

// Store keeps artifacts on disk and serves them over HTTP. Repository
// tarballs are addressed by owner key (the Repository object's namespaced
// name) and shared by source ref.
type Store struct {
	dir     string
	baseURL string

	mu     sync.Mutex
	owners map[string]*tarball   // owner key → tarball
	byRef  map[string]*tarball   // source ref → tarball
	byID   map[string]*tarball   // random id → tarball
	blobs  map[string]*blobEntry // sha256 digest → workspace bundle
}

// NewStore builds a Store rooted at dir, minting URLs under baseURL (the
// cluster-internal address agents reach, e.g.
// http://patchy-source-controller.patchy.svc:9790).
func NewStore(dir, baseURL string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("artifact dir: %w", err)
	}
	s := &Store{
		dir:     dir,
		baseURL: strings.TrimSuffix(baseURL, "/"),
		owners:  make(map[string]*tarball),
		byRef:   make(map[string]*tarball),
		byID:    make(map[string]*tarball),
		blobs:   make(map[string]*blobEntry),
	}
	// Repository tarballs are reproducible (a restart re-fetches), but
	// workspace blobs are not (only the client can rebuild one), so their
	// index is recovered from disk.
	if err := s.rescanBlobs(); err != nil {
		return nil, err
	}
	return s, nil
}

// Ref is the source ref a tarball is shared under: the repository URL and
// the commit SHA it was archived at.
func Ref(repoURL, sha string) string { return repoURL + "@" + sha }

// Put stores the tarball read from r under ref for the owner key, replacing
// whatever the key held before, and returns its serving info. maxBytes caps
// the tarball (0 means unbounded): a larger one is discarded with
// ErrTarballTooLarge. If another owner stored the same ref meanwhile, the
// key joins that copy and the new bytes are discarded.
func (s *Store) Put(key, ref string, r io.Reader, maxBytes int64) (*Info, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, fmt.Errorf("artifact id: %w", err)
	}
	id := hex.EncodeToString(idBytes[:])

	path := filepath.Join(s.dir, id+".tar.gz")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return nil, fmt.Errorf("artifact file: %w", err)
	}
	if maxBytes > 0 {
		r = io.LimitReader(r, maxBytes+1)
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, h), r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("write artifact: %w", err)
	}
	if maxBytes > 0 && size > maxBytes {
		_ = os.Remove(path)
		return nil, ErrTarballTooLarge
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.byRef[ref]
	if ok {
		_ = os.Remove(path) // a concurrent fetch of the same ref won
	} else {
		t = &tarball{
			id: id, path: path, ref: ref, digest: hex.EncodeToString(h.Sum(nil)), size: size,
			fetchedAt: time.Now(), owners: map[string]struct{}{},
		}
		s.byRef[ref] = t
		s.byID[id] = t
	}
	s.attachLocked(key, t)
	return s.info(t), nil
}

// Adopt points the owner key at the tarball already stored for ref, without
// fetching anything, and reports whether there was one.
func (s *Store) Adopt(key, ref string) (*Info, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.byRef[ref]
	if !ok {
		return nil, false
	}
	s.attachLocked(key, t)
	return s.info(t), true
}

// Get returns the stored artifact info for the owner key, if present.
func (s *Store) Get(key string) (*Info, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.owners[key]
	if !ok {
		return nil, false
	}
	return s.info(t), true
}

// Delete lets go of the owner key's tarball, if any; the file goes with its
// last owner.
func (s *Store) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.detachLocked(key)
}

// attachLocked makes t the owner key's tarball, letting go of any other.
func (s *Store) attachLocked(key string, t *tarball) {
	if cur, ok := s.owners[key]; ok && cur == t {
		return
	}
	s.detachLocked(key)
	t.owners[key] = struct{}{}
	s.owners[key] = t
}

// detachLocked removes the owner key, and the tarball once nothing owns it.
func (s *Store) detachLocked(key string) {
	t, ok := s.owners[key]
	if !ok {
		return
	}
	delete(s.owners, key)
	delete(t.owners, key)
	if len(t.owners) == 0 {
		delete(s.byRef, t.ref)
		delete(s.byID, t.id)
		_ = os.Remove(t.path)
	}
}

func (s *Store) info(t *tarball) *Info {
	return &Info{
		URL: s.baseURL + "/artifacts/" + t.id + ".tar.gz", Digest: t.digest, Size: t.size, FetchedAt: t.fetchedAt,
	}
}

// Handler serves GET /artifacts/<id>.tar.gz: 32-hex ids are repository
// tarballs, 64-hex ids are content-addressed workspace blobs.
func (s *Store) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /artifacts/{file}", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(r.PathValue("file"), ".tar.gz")
		if blobDigest(id) {
			s.serveBlob(w, r, id)
			return
		}
		s.mu.Lock()
		t, ok := s.byID[id]
		var path string
		if ok {
			path = t.path
		}
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		http.ServeFile(w, r, path)
	})
	return mux
}
