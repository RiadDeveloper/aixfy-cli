package resolver

// P2 fix-F repro tests (2026-11-21, T5 3c):
// RemoteRepository.resolveSnapshotPath turned every metadata problem
// into errSnapshotMetadataMissing ("try the next repo"): a failed
// fetch (HTTP 500 after retries) and a malformed metadata document
// were both masked as "no metadata here", so the build silently fell
// back to the literal -SNAPSHOT filename and failed later with a
// confusing "POM not found". Only a real 404 means "missing"; fetch
// and parse errors must propagate.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fixF3cServer(t *testing.T, metadataStatus int, metadataBody string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
			w.WriteHeader(metadataStatus)
			_, _ = w.Write([]byte(metadataBody))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func TestFixF_SnapshotMetadataFetchErrorPropagates(t *testing.T) {
	srv := fixF3cServer(t, http.StatusInternalServerError, "boom")
	defer srv.Close()
	repo := NewRemoteRepository(srv.URL, "test", nil)
	coord, err := ParseArtifactCoordinate("com.example:demo:1.0-SNAPSHOT")
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.resolveSnapshotPath(coord, "pom")
	if err == nil {
		t.Fatalf("a metadata fetch failure must be an error, not a silent fallback")
	}
	if errors.Is(err, errSnapshotMetadataMissing) {
		t.Fatalf("a metadata fetch failure must not be masked as %q: %v", errSnapshotMetadataMissing, err)
	}
	if _, err := repo.FetchPom(coord); err == nil {
		t.Fatalf("FetchPom must fail loudly when the snapshot metadata fetch fails, not fall back to the literal path")
	}
}

func TestFixF_SnapshotMetadataParseErrorPropagates(t *testing.T) {
	srv := fixF3cServer(t, http.StatusOK, "this is not xml <oops")
	defer srv.Close()
	repo := NewRemoteRepository(srv.URL, "test", nil)
	coord, err := ParseArtifactCoordinate("com.example:demo:1.0-SNAPSHOT")
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.resolveSnapshotPath(coord, "pom")
	if err == nil {
		t.Fatalf("a malformed metadata document must be an error, not a silent fallback")
	}
	if errors.Is(err, errSnapshotMetadataMissing) {
		t.Fatalf("a malformed metadata document must not be masked as %q: %v", errSnapshotMetadataMissing, err)
	}
}

func TestFixF_SnapshotMetadataMissingStillFallsBack(t *testing.T) {
	srv := fixF3cServer(t, http.StatusNotFound, "")
	defer srv.Close()
	repo := NewRemoteRepository(srv.URL, "test", nil)
	coord, err := ParseArtifactCoordinate("com.example:demo:1.0-SNAPSHOT")
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.resolveSnapshotPath(coord, "pom")
	if !errors.Is(err, errSnapshotMetadataMissing) {
		t.Fatalf("a 404 for the metadata must stay %q, got %v", errSnapshotMetadataMissing, err)
	}
}
