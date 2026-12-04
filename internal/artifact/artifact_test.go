// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), "http://artifacts.local")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func TestPutGetServe(t *testing.T) {
	s := newStore(t)
	body := "tarball-bytes"
	info, err := s.Put("patchy/finding-1-src", Ref("https://github.com/acme/orders", "abc"), strings.NewReader(body), 0)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	sum := sha256.Sum256([]byte(body))
	if info.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("Put digest = %q, want sha256 of body", info.Digest)
	}
	if info.Size != int64(len(body)) {
		t.Errorf("Put size = %d, want %d", info.Size, len(body))
	}
	if !strings.HasPrefix(info.URL, "http://artifacts.local/artifacts/") || !strings.HasSuffix(info.URL, ".tar.gz") {
		t.Errorf("Put url = %q, want http://artifacts.local/artifacts/<id>.tar.gz", info.URL)
	}

	got, ok := s.Get("patchy/finding-1-src")
	if !ok || got.Digest != info.Digest || got.URL != info.URL {
		t.Errorf("Get = %+v (ok=%v), want %+v", got, ok, info)
	}

	path := strings.TrimPrefix(info.URL, "http://artifacts.local")
	req := httptest.NewRequest("GET", path, nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != 200 || rr.Body.String() != body {
		t.Errorf("GET %s = %d %q, want 200 %q", path, rr.Code, rr.Body.String(), body)
	}
}

func TestPutReplacesAndInvalidatesOldURL(t *testing.T) {
	s := newStore(t)
	first, err := s.Put("k", "r@1", strings.NewReader("v1"), 0)
	if err != nil {
		t.Fatalf("Put v1: %v", err)
	}
	second, err := s.Put("k", "r@2", strings.NewReader("v2"), 0)
	if err != nil {
		t.Fatalf("Put v2: %v", err)
	}
	if first.URL == second.URL {
		t.Errorf("replacement kept URL %q, want a fresh id", first.URL)
	}

	oldPath := strings.TrimPrefix(first.URL, "http://artifacts.local")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", oldPath, nil))
	if rr.Code != 404 {
		t.Errorf("GET replaced artifact = %d, want 404", rr.Code)
	}
}

func TestDelete(t *testing.T) {
	s := newStore(t)
	info, err := s.Put("k", "r@1", strings.NewReader("v"), 0)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	s.Delete("k")
	if _, ok := s.Get("k"); ok {
		t.Error("Get after Delete reported present")
	}
	rr := httptest.NewRecorder()
	path := strings.TrimPrefix(info.URL, "http://artifacts.local")
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
	if rr.Code != 404 {
		t.Errorf("GET deleted artifact = %d, want 404", rr.Code)
	}
}

func TestUnknownIDIs404(t *testing.T) {
	s := newStore(t)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/artifacts/deadbeef.tar.gz", nil))
	if rr.Code != 404 {
		t.Errorf("GET unknown artifact = %d, want 404", rr.Code)
	}
}

// get serves the URL's path and returns the status code.
func get(t *testing.T, s *Store, url string) int {
	t.Helper()
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest("GET", strings.TrimPrefix(url, "http://artifacts.local"), nil))
	return rr.Code
}

// TestSameRefIsSharedUntilLastOwnerLetsGo: owners pinned to the same
// repository and SHA share one tarball (one download, one URL), and the file
// outlives every owner but the last.
func TestSameRefIsSharedUntilLastOwnerLetsGo(t *testing.T) {
	s := newStore(t)
	ref := Ref("https://github.com/acme/orders", "abc")
	if _, ok := s.Adopt("a", ref); ok {
		t.Fatal("Adopt on an empty store reported a tarball")
	}
	first, err := s.Put("a", ref, strings.NewReader("v"), 0)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	shared, ok := s.Adopt("b", ref)
	if !ok || *shared != *first {
		t.Fatalf("Adopt = %+v (ok=%v), want the stored %+v", shared, ok, first)
	}
	// A racing second fetch of the same ref joins the first copy.
	raced, err := s.Put("c", ref, strings.NewReader("v"), 0)
	if err != nil || raced.URL != first.URL {
		t.Fatalf("Put of a stored ref = %+v, %v; want the existing URL %s", raced, err, first.URL)
	}
	if _, ok := s.Adopt("d", Ref("https://github.com/acme/orders", "def")); ok {
		t.Error("Adopt matched a different SHA")
	}

	s.Delete("a")
	s.Delete("c")
	if code := get(t, s, first.URL); code != 200 {
		t.Fatalf("GET with an owner left = %d, want 200", code)
	}
	if got, ok := s.Get("b"); !ok || got.URL != first.URL {
		t.Errorf("Get(b) = %+v (ok=%v), want the shared tarball", got, ok)
	}
	s.Delete("b")
	if code := get(t, s, first.URL); code != 404 {
		t.Errorf("GET after the last owner let go = %d, want 404", code)
	}
	if _, ok := s.Adopt("e", ref); ok {
		t.Error("Adopt found a tarball whose owners are all gone")
	}
}

// TestPutOverCapStoresNothing: a tarball over the cap is discarded and the
// key keeps nothing.
func TestPutOverCapStoresNothing(t *testing.T) {
	s := newStore(t)
	if _, err := s.Put("k", "r@1", strings.NewReader(strings.Repeat("x", 17)), 16); !errors.Is(err, ErrTarballTooLarge) {
		t.Fatalf("Put over the cap = %v, want ErrTarballTooLarge", err)
	}
	if _, ok := s.Get("k"); ok {
		t.Error("over-cap tarball stored for the key")
	}
	if _, ok := s.Adopt("j", "r@1"); ok {
		t.Error("over-cap tarball stored under its ref")
	}
	if _, err := s.Put("k", "r@1", strings.NewReader(strings.Repeat("x", 16)), 16); err != nil {
		t.Errorf("Put at the cap = %v, want stored", err)
	}
}
