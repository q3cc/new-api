package objectstore

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeVersion is one stored version or, when marker is set, a delete marker.
type fakeVersion struct {
	id     string
	marker bool
}

// fakeS3 is a path-style bucket that keeps every version of a key, oldest
// first, the way a versioned S3 bucket does.
type fakeS3 struct {
	mu             sync.Mutex
	versions       map[string][]fakeVersion
	nextID         int
	versioned      bool
	denyVersions   bool
	hideVersions   bool
	deleteRequests int
	badContentMD5  int
}

func newFakeS3(t *testing.T, fake *fakeS3) *Store {
	t.Helper()
	if fake.versions == nil {
		fake.versions = map[string][]fakeVersion{}
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return New(server.URL, "us-east-1", "bucket", "test-key", "test-secret", true, time.Minute)
}

func (f *fakeS3) put(key string, marker bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.versions[key] = append(f.versions[key], fakeVersion{id: fmt.Sprintf("v%d", f.nextID), marker: marker})
}

func (f *fakeS3) snapshot() map[string][]fakeVersion {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := map[string][]fakeVersion{}
	for key, versions := range f.versions {
		copied[key] = slices.Clone(versions)
	}
	return copied
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	query := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && query.Has("delete"):
		body, _ := io.ReadAll(r.Body)
		f.deleteRequests++
		sum := md5.Sum(body)
		if r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]) {
			f.badContentMD5++
		}
		var request struct {
			Objects []struct {
				Key       string `xml:"Key"`
				VersionId string `xml:"VersionId"`
			} `xml:"Object"`
		}
		if err := xml.Unmarshal(body, &request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, object := range request.Objects {
			f.deleteObject(object.Key, object.VersionId)
		}
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><DeleteResult></DeleteResult>`)
	case r.Method == http.MethodGet && query.Has("versions"):
		if f.denyVersions {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`)
			return
		}
		var listing strings.Builder
		listing.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListVersionsResult><IsTruncated>false</IsTruncated>`)
		modified := time.Now().UTC().Format(time.RFC3339)
		for _, key := range f.sortedKeys(query.Get("prefix")) {
			versions := f.versions[key]
			if f.hideVersions {
				break
			}
			for i, version := range versions {
				element := "Version"
				if version.marker {
					element = "DeleteMarker"
				}
				fmt.Fprintf(&listing, "<%s><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%t</IsLatest><LastModified>%s</LastModified></%s>",
					element, key, version.id, i == len(versions)-1, modified, element)
			}
		}
		listing.WriteString("</ListVersionsResult>")
		_, _ = io.WriteString(w, listing.String())
	case r.Method == http.MethodGet && query.Get("list-type") == "2":
		var listing strings.Builder
		listing.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated>`)
		for _, key := range f.sortedKeys(query.Get("prefix")) {
			versions := f.versions[key]
			if versions[len(versions)-1].marker {
				continue
			}
			fmt.Fprintf(&listing, "<Contents><Key>%s</Key><LastModified>%s</LastModified></Contents>", key, time.Now().UTC().Format(time.RFC3339))
		}
		listing.WriteString("</ListBucketResult>")
		_, _ = io.WriteString(w, listing.String())
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) sortedKeys(prefix string) []string {
	var keys []string
	for key := range f.versions {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// deleteObject removes one version, or without a version id stacks a delete
// marker on a versioned bucket and drops the object on an unversioned one.
func (f *fakeS3) deleteObject(key, versionID string) {
	versions, ok := f.versions[key]
	if !ok {
		return
	}
	if versionID == "" {
		if !f.versioned {
			delete(f.versions, key)
			return
		}
		f.nextID++
		f.versions[key] = append(versions, fakeVersion{id: fmt.Sprintf("v%d", f.nextID), marker: true})
		return
	}
	versions = slices.DeleteFunc(versions, func(version fakeVersion) bool { return version.id == versionID })
	if len(versions) == 0 {
		delete(f.versions, key)
		return
	}
	f.versions[key] = versions
}

func TestDeleteKeysRemovesEveryVersionOfExactKey(t *testing.T) {
	fake := &fakeS3{versioned: true}
	store := newFakeS3(t, fake)
	const key = "u/1/sync/s/abc.gz"
	fake.put(key, false)
	fake.put(key, true)
	fake.put(key, false)
	fake.put(key+".old", false)
	fake.put("u/1/sync/s/abd.gz", false)

	require.NoError(t, store.DeleteKeys(context.Background(), []string{key}))

	remaining := fake.snapshot()
	assert.NotContains(t, remaining, key)
	assert.Len(t, remaining[key+".old"], 1)
	assert.Len(t, remaining["u/1/sync/s/abd.gz"], 1)
}

func TestVersionListingAccessDeniedFallsBackToCurrentObjects(t *testing.T) {
	fake := &fakeS3{denyVersions: true}
	store := newFakeS3(t, fake)
	fake.put("u/1/pg/c/seg/a.json.gz", false)
	fake.put("u/1/pg/c/seg/b.json.gz", false)
	fake.put("u/1/sync/s/k.gz", false)
	fake.put("u/2/sync/s/k.gz", false)
	ctx := context.Background()

	versions, err := store.ListVersions(ctx, "u/1/pg/c/seg/")
	require.NoError(t, err)
	assert.Len(t, versions, 2)
	require.NoError(t, store.DeletePrefix(ctx, "u/1/pg/"))
	require.NoError(t, store.DeleteKeys(ctx, []string{"u/1/sync/s/k.gz"}))

	remaining := fake.snapshot()
	assert.Equal(t, []string{"u/2/sync/s/k.gz"}, slices.Sorted(maps.Keys(remaining)))
}

func TestDeleteKeysRemovesObjectsMissingFromVersionListing(t *testing.T) {
	fake := &fakeS3{hideVersions: true}
	store := newFakeS3(t, fake)
	fake.put("u/1/sync/s/k.gz", false)
	fake.put("u/1/sync/s/other.gz", false)

	require.NoError(t, store.DeleteKeys(context.Background(), []string{"u/1/sync/s/k.gz"}))

	assert.Equal(t, []string{"u/1/sync/s/other.gz"}, slices.Sorted(maps.Keys(fake.snapshot())))
}

func TestDeleteObjectsSendsContentMD5(t *testing.T) {
	fake := &fakeS3{versioned: true}
	store := newFakeS3(t, fake)
	fake.put("p/a", false)
	fake.put("p/b", true)
	ctx := context.Background()

	require.NoError(t, store.DeleteKeys(ctx, []string{"p/a"}))
	require.NoError(t, store.DeletePrefix(ctx, "p/"))
	require.NoError(t, store.DeleteVersions(ctx, []ObjectVersion{{Key: "p/c"}}))

	assert.Positive(t, fake.deleteRequests)
	assert.Zero(t, fake.badContentMD5)
}
