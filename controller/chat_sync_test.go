package controller

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func chatSyncHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// upload sends one batch and returns each session's status by id.
func (env *clientDeviceTestEnv) upload(t *testing.T, bearer, device string, sessions ...map[string]any) map[string]map[string]any {
	t.Helper()
	status, response := env.do(t, http.MethodPut, "/api/user/chat-sessions", bearer, map[string]any{"device_name": device, "sessions": sessions})
	require.Equal(t, http.StatusOK, status, response)
	results := map[string]map[string]any{}
	for _, item := range response["data"].(map[string]any)["results"].([]any) {
		result := item.(map[string]any)
		results[result["session_id"].(string)] = result
	}
	return results
}

func chatSession(id, content, baseHash string) map[string]any {
	return map[string]any{"session_id": id, "name": "Chat " + id, "content": content, "message_count": 2, "client_updated_at": 1700000000000, "base_hash": baseHash}
}

func TestChatSyncPullAllAndManualUpload(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		// A second signed-in device of the same user, e.g. the phone.
		_, phone := createAccessTokenTestSession(t, env.userID, "phone-session")

		results := env.upload(t, env.userJWT, "Laptop", chatSession("s-1", `{"v":1}`, ""), chatSession("s-2", `{"v":"two"}`, ""))
		assert.Equal(t, model.ChatSyncSaved, results["s-1"]["status"])
		assert.Equal(t, chatSyncHash(`{"v":1}`), results["s-1"]["content_hash"])

		// The list carries what a client needs to decide what to fetch, never content.
		status, response := env.do(t, http.MethodGet, "/api/user/chat-sessions", phone, nil)
		require.Equal(t, http.StatusOK, status, response)
		data := response["data"].(map[string]any)
		sessions := data["sessions"].([]any)
		require.Len(t, sessions, 2)
		for _, item := range sessions {
			assert.NotContains(t, item.(map[string]any), "content")
			assert.Equal(t, "Laptop", item.(map[string]any)["device_name"])
		}
		assert.EqualValues(t, 2, data["usage"].(map[string]any)["sessions"])

		// Pull: the other device fetches content by id.
		status, response = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", phone, map[string]any{"session_ids": []string{"s-1", "s-2", "missing"}})
		require.Equal(t, http.StatusOK, status, response)
		fetched := response["data"].(map[string]any)["sessions"].([]any)
		require.Len(t, fetched, 2)
		contents := map[string]string{}
		for _, item := range fetched {
			contents[item.(map[string]any)["session_id"].(string)] = item.(map[string]any)["content"].(string)
		}
		assert.Equal(t, `{"v":"two"}`, contents["s-2"])

		// Uploading an unchanged session writes nothing.
		results = env.upload(t, env.userJWT, "Laptop", chatSession("s-1", `{"v":1}`, chatSyncHash(`{"v":1}`)))
		assert.Equal(t, model.ChatSyncUnchanged, results["s-1"]["status"])

		// The phone edits s-1 on top of the version it pulled.
		results = env.upload(t, phone, "Phone", chatSession("s-1", `{"v":"phone"}`, chatSyncHash(`{"v":1}`)))
		assert.Equal(t, model.ChatSyncSaved, results["s-1"]["status"])

		// The laptop's stale upload is refused with the cloud's version, until forced.
		results = env.upload(t, env.userJWT, "Laptop", chatSession("s-1", `{"v":"laptop"}`, chatSyncHash(`{"v":1}`)))
		assert.Equal(t, model.ChatSyncConflict, results["s-1"]["status"])
		assert.Equal(t, chatSyncHash(`{"v":"phone"}`), results["s-1"]["content_hash"])
		forced := chatSession("s-1", `{"v":"laptop"}`, chatSyncHash(`{"v":1}`))
		forced["force"] = true
		results = env.upload(t, env.userJWT, "Laptop", forced)
		assert.Equal(t, model.ChatSyncSaved, results["s-1"]["status"])

		// Deleting from the cloud is per session.
		status, _ = env.do(t, http.MethodDelete, "/api/user/chat-sessions/s-2", env.userJWT, nil)
		assert.Equal(t, http.StatusOK, status)
		status, _ = env.do(t, http.MethodDelete, "/api/user/chat-sessions/s-2", env.userJWT, nil)
		assert.Equal(t, http.StatusNotFound, status)
	})
}

func TestChatSyncLimitsAndAccess(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		t.Run("the session count limit holds per upload", func(t *testing.T) {
			operation_setting.GetChatSyncSetting().MaxSessionsPerUser = 2
			results := env.upload(t, env.userJWT, "Laptop", chatSession("a", "{}", ""), chatSession("b", "{}", ""), chatSession("c", "{}", ""))
			assert.Equal(t, model.ChatSyncSaved, results["b"]["status"])
			assert.Equal(t, model.ChatSyncLimited, results["c"]["status"])
			// Replacing a stored session stays allowed at the limit.
			results = env.upload(t, env.userJWT, "Laptop", chatSession("a", `{"edited":true}`, chatSyncHash("{}")))
			assert.Equal(t, model.ChatSyncSaved, results["a"]["status"])
			operation_setting.GetChatSyncSetting().MaxSessionsPerUser = 2000
		})

		t.Run("the storage limit counts content bytes", func(t *testing.T) {
			operation_setting.GetChatSyncSetting().MaxMegabytesPerUser = 1
			results := env.upload(t, env.userJWT, "Laptop", chatSession("big", strings.Repeat("x", 1<<20), ""))
			assert.Equal(t, model.ChatSyncLimited, results["big"]["status"])
			operation_setting.GetChatSyncSetting().MaxMegabytesPerUser = 200
		})

		t.Run("a session over the size limit is reported, not stored", func(t *testing.T) {
			results := env.upload(t, env.userJWT, "Laptop", chatSession("huge", strings.Repeat("x", operation_setting.ChatSyncMaxSessionBytes+1), ""))
			assert.Equal(t, "too_large", results["huge"]["status"])
		})

		t.Run("one user cannot read another user's sessions", func(t *testing.T) {
			other := model.User{Username: "chat-sync-other", Password: "x", AffCode: "chat-sync-other", Status: common.UserStatusEnabled, AuthVersion: 1}
			require.NoError(t, model.DB.Create(&other).Error)
			_, otherJWT := createAccessTokenTestSession(t, other.Id, "other-session")
			_, response := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", otherJWT, map[string]any{"session_ids": []string{"a", "b"}})
			assert.Empty(t, response["data"].(map[string]any)["sessions"])
			status, _ := env.do(t, http.MethodDelete, "/api/user/chat-sessions/a", otherJWT, nil)
			assert.Equal(t, http.StatusNotFound, status)
		})

		t.Run("access tokens are refused", func(t *testing.T) {
			pat, _ := createScopedAccessToken(t, env.userID, 0, "profile:read")
			status, _ := env.do(t, http.MethodGet, "/api/user/chat-sessions", pat, nil)
			assert.Equal(t, http.StatusForbidden, status)
		})

		t.Run("chat sync can be switched off", func(t *testing.T) {
			operation_setting.GetChatSyncSetting().Enabled = false
			status, response := env.do(t, http.MethodGet, "/api/user/chat-sessions", env.userJWT, nil)
			assert.Equal(t, http.StatusForbidden, status)
			assert.Equal(t, "CHAT_SYNC_DISABLED", response["code"])
		})
	})
}

// fakeBucket is an in-memory S3 endpoint, path style, that enforces the
// signed checksum and length of an upload the way the bucket does.
type fakeBucket struct {
	mu       sync.Mutex
	objects  map[string][]byte
	modified map[string]time.Time
	// downloads counts object reads; failPut refuses a write it returns true for.
	downloads int
	failPut   func() bool
}

func (b *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		var request struct {
			Objects []struct {
				Key string `xml:"Key"`
			} `xml:"Object"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = xml.Unmarshal(body, &request)
		for _, object := range request.Objects {
			delete(b.objects, object.Key)
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><DeleteResult></DeleteResult>`))
	case r.Method == http.MethodGet && r.URL.Query().Has("versions"):
		prefix := r.URL.Query().Get("prefix")
		var listing strings.Builder
		listing.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListVersionsResult><IsTruncated>false</IsTruncated>`)
		for stored := range b.objects {
			if strings.HasPrefix(stored, prefix) {
				listing.WriteString("<Version><Key>" + stored + "</Key><VersionId>null</VersionId><IsLatest>true</IsLatest><LastModified>" +
					b.modified[stored].UTC().Format(time.RFC3339) + "</LastModified></Version>")
			}
		}
		listing.WriteString("</ListVersionsResult>")
		_, _ = w.Write([]byte(listing.String()))
	case r.Method == http.MethodPut && b.failPut != nil && b.failPut():
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		if r.Header.Get("X-Amz-Checksum-Sha256") != base64.StdEncoding.EncodeToString(sum[:]) || r.ContentLength != int64(len(body)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.objects[key] = body
		b.modified[key] = time.Now()
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		data, ok := b.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Last-Modified", b.modified[key].UTC().Format(http.TimeFormat))
		if r.Method == http.MethodGet {
			b.downloads++
			_, _ = w.Write(data)
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// age makes the objects under prefix look uploaded that long ago.
func (b *fakeBucket) age(prefix string, by time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.modified {
		if strings.HasPrefix(key, prefix) {
			b.modified[key] = b.modified[key].Add(-by)
		}
	}
}

func (b *fakeBucket) keys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.objects))
}

// useFakeBucket points chat sync at a fake bucket for one test.
func useFakeBucket(t *testing.T) *fakeBucket {
	t.Helper()
	bucket := &fakeBucket{objects: map[string][]byte{}, modified: map[string]time.Time{}}
	server := httptest.NewServer(bucket)
	settings := operation_setting.GetObjectStorageSetting()
	previous := *settings
	*settings = operation_setting.ObjectStorageSetting{
		Enabled: true, Endpoint: server.URL, Region: "us-east-1", Bucket: "chats", PathStyle: true,
		AccessKeyId: "test-access", Secret: "test-secret", PresignTTLSeconds: 300, SyncEnabled: true, PlaygroundEnabled: true,
		DailyDownloadMegabytesPerUser: 1, DailyUploadMegabytesPerUser: 100,
	}
	t.Cleanup(func() {
		*settings = previous
		server.Close()
	})
	return bucket
}

func gzipText(t *testing.T, text string) ([]byte, string) {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte(text))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	sum := sha256.Sum256(compressed.Bytes())
	return compressed.Bytes(), hex.EncodeToString(sum[:])
}

// sendSigned performs a signed bucket request the way a client does.
func sendSigned(t *testing.T, signed map[string]any, body []byte) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(signed["method"].(string), signed["url"].(string), bytes.NewReader(body))
	require.NoError(t, err)
	if headers, ok := signed["headers"].(map[string]any); ok {
		for name, value := range headers {
			if !strings.EqualFold(name, "Content-Length") {
				request.Header.Set(name, value.(string))
			}
		}
	}
	request.Header.Set("Accept-Encoding", "identity")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, data
}

func TestChatSyncObjectStorage(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		ctx := t.Context()
		intent := func(sessions ...map[string]any) map[string]map[string]any {
			status, response := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": sessions})
			require.Equal(t, http.StatusOK, status, response)
			byID := map[string]map[string]any{}
			for _, item := range response["data"].(map[string]any)["sessions"].([]any) {
				byID[item.(map[string]any)["session_id"].(string)] = item.(map[string]any)
			}
			return byID
		}
		commit := func(id, content, objectSha string, size int, baseHash string) map[string]any {
			return env.upload(t, env.userJWT, "Laptop", map[string]any{
				"session_id": id, "name": "Chat " + id, "message_count": 2, "base_hash": baseHash,
				"content_hash": chatSyncHash(content), "object_sha256": objectSha, "object_size": size, "original_size": len(content),
			})[id]
		}

		status, response := env.do(t, http.MethodGet, "/api/user/chat-sessions", env.userJWT, nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, true, response["data"].(map[string]any)["object_storage"])

		// Upload: sign, send the bytes straight to the bucket, commit.
		first := `{"messages":["hello"]}`
		data, sha := gzipText(t, first)
		signed := intent(map[string]any{"session_id": "s-1", "object_sha256": sha, "object_size": len(data)})["s-1"]
		require.Equal(t, "upload", signed["status"])
		code, _ := sendSigned(t, signed["upload"].(map[string]any), []byte("tampered bytes"))
		assert.Equal(t, http.StatusBadRequest, code, "the bucket refuses bytes other than the signed ones")
		code, _ = sendSigned(t, signed["upload"].(map[string]any), data)
		require.Equal(t, http.StatusOK, code)
		result := commit("s-1", first, sha, len(data), "")
		assert.Equal(t, model.ChatSyncSaved, result["status"])
		assert.Equal(t, chatSyncHash(first), result["content_hash"], "clients keep comparing the hash of the uncompressed content")

		// A commit of an object nobody uploaded is refused per session.
		_, missingSha := gzipText(t, "never sent")
		assert.Equal(t, "missing", commit("s-2", "never sent", missingSha, 30, "")["status"])

		// Signing the stored object again needs no upload.
		assert.Equal(t, "exists", intent(map[string]any{"session_id": "s-1", "object_sha256": sha, "object_size": len(data)})["s-1"]["status"])

		// A direct client downloads from the bucket; an older one gets content.
		status, response = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"s-1"}, "direct": true})
		require.Equal(t, http.StatusOK, status, response)
		fetched := response["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		assert.NotContains(t, fetched, "content")
		code, body := sendSigned(t, fetched["download"].(map[string]any), nil)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, data, body)
		_, response = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"s-1"}})
		assert.Equal(t, first, response["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])

		// An older client's upload lands in the bucket too.
		results := env.upload(t, env.userJWT, "Phone", chatSession("s-3", `{"v":"old client"}`, ""))
		assert.Equal(t, model.ChatSyncSaved, results["s-3"]["status"])
		assert.Equal(t, chatSyncHash(`{"v":"old client"}`), results["s-3"]["content_hash"])
		require.Len(t, bucket.keys(), 2)

		// Replacing and deleting queue the old objects; the queue removes them.
		second := `{"messages":["hello","again"]}`
		data2, sha2 := gzipText(t, second)
		signed = intent(map[string]any{"session_id": "s-1", "object_sha256": sha2, "object_size": len(data2)})["s-1"]
		code, _ = sendSigned(t, signed["upload"].(map[string]any), data2)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, model.ChatSyncSaved, commit("s-1", second, sha2, len(data2), chatSyncHash(first))["status"])
		status, _ = env.do(t, http.MethodDelete, "/api/user/chat-sessions/s-3", env.userJWT, nil)
		require.Equal(t, http.StatusOK, status)
		store := objectstore.Current()
		require.NoError(t, service.RunObjectDeletions(ctx, store, time.Now()))
		stored, err := model.GetChatSyncSessionKeys(env.userID, []string{"s-1"})
		require.NoError(t, err)
		assert.Equal(t, []string{stored["s-1"]}, bucket.keys())

		// An upload nobody committed is removed once its record expires.
		orphan, orphanSha := gzipText(t, "abandoned")
		signed = intent(map[string]any{"session_id": "s-4", "object_sha256": orphanSha, "object_size": len(orphan)})["s-4"]
		code, _ = sendSigned(t, signed["upload"].(map[string]any), orphan)
		require.Equal(t, http.StatusOK, code)
		require.NoError(t, service.RemoveExpiredObjectUploads(ctx, store, time.Now().Add(2*time.Hour)))
		assert.Equal(t, []string{stored["s-1"]}, bucket.keys())

		// Downloads count against the daily allowance (1 MiB here).
		noise := make([]byte, 1600<<10)
		_, err = rand.Read(noise)
		require.NoError(t, err)
		large := base64.StdEncoding.EncodeToString(noise)
		largeData, largeSha := gzipText(t, large)
		require.Greater(t, len(largeData), 1<<20)
		signed = intent(map[string]any{"session_id": "s-5", "object_sha256": largeSha, "object_size": len(largeData)})["s-5"]
		code, _ = sendSigned(t, signed["upload"].(map[string]any), largeData)
		require.Equal(t, http.StatusOK, code)
		t.Run("verification and download share the daily allowance", func(t *testing.T) {
			// Isolate the allowance from other dialects that reuse the same user ID.
			previousRedis, previousClient := common.RedisEnabled, common.RDB
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr()})
			common.RedisEnabled, common.RDB = true, client
			defer func() {
				common.RedisEnabled, common.RDB = previousRedis, previousClient
				_ = client.Close()
			}()
			write := map[string]any{
				"session_id": "s-5", "object_sha256": largeSha, "object_size": len(largeData),
				"content_hash": chatSyncHash(large), "original_size": len(large), "generation": signed["generation"],
			}
			before := bucket.downloads
			status, response := env.do(t, http.MethodPut, "/api/user/chat-sessions", env.userJWT, map[string]any{"sessions": []any{write}})
			require.Equal(t, http.StatusTooManyRequests, status)
			assert.Equal(t, "OBJECT_QUOTA_EXCEEDED", response["code"])
			assert.Equal(t, before, bucket.downloads)
			// Enough for one verification, but not a second, client-side download.
			operation_setting.GetObjectStorageSetting().DailyDownloadMegabytesPerUser = (len(largeData) + (1 << 20) - 1) >> 20
			result := env.upload(t, env.userJWT, "Laptop", write)
			require.Equal(t, model.ChatSyncSaved, result["s-5"]["status"])
			status, response = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"s-5"}, "direct": true})
			assert.Equal(t, http.StatusTooManyRequests, status)
			assert.Equal(t, "OBJECT_QUOTA_EXCEEDED", response["code"])
		})

		// Deleting the account removes everything it kept in the bucket.
		require.NoError(t, model.DB.AutoMigrate(&model.ExternalIdentityClaim{}, &model.Token{}))
		_, err = (&model.User{Id: env.userID}).HardDelete()
		require.NoError(t, err)
		require.NoError(t, service.RunObjectDeletions(ctx, store, time.Now()))
		assert.Empty(t, bucket.keys())
	})
}

func TestChatSyncReuploadDuringCleanup(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		b := useFakeBucket(t)
		started, finish := make(chan struct{}), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				close(started)
				<-finish
			}
			b.ServeHTTP(w, r)
		}))
		defer srv.Close()
		operation_setting.GetObjectStorageSetting().Endpoint = srv.URL
		put := func(content, base string) any {
			return env.upload(t, env.userJWT, "Phone", chatSession("rev", content, base))["rev"]["status"]
		}
		require.Equal(t, model.ChatSyncSaved, put("A", ""))
		require.Equal(t, model.ChatSyncSaved, put("B", chatSyncHash("A")))
		done := make(chan error, 1)
		go func() { done <- service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now()) }()
		select {
		case <-started:
		case err := <-done:
			t.Fatalf("unexpected early completion %v", err)
		case <-time.After(time.Second * 5):
			close(finish)
			t.Fatal("timeout")
		}
		result := func() any {
			defer close(finish)
			return put("A", chatSyncHash("B"))
		}()
		require.NoError(t, <-done)
		require.Equal(t, model.ChatSyncSaved, result)
		status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"rev"}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, "A", body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
	})
}

func TestChatSyncDirectUncompressedLimit(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		content := "{\"messages\":[\"" + strings.Repeat("x", operation_setting.ChatSyncMaxSessionBytes) + "\"]}"
		data, sha := gzipText(t, content)
		write := map[string]any{"session_id": "big", "object_sha256": sha, "object_size": len(data), "content_hash": chatSyncHash(content)}
		status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{write}})
		require.Equal(t, http.StatusOK, status)
		item := body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		code, _ := sendSigned(t, item["upload"].(map[string]any), data)
		require.Equal(t, http.StatusOK, code)
		write["generation"] = item["generation"]
		for _, size := range []int{1, 0, len(content)} {
			write["original_size"] = size
			assert.Equal(t, chatSyncTooLarge, env.upload(t, env.userJWT, "Phone", write)["big"]["status"])
		}
		require.Equal(t, chatSyncTooLarge, env.upload(t, env.userJWT, "Phone", chatSession("big", content, ""))["big"]["status"])
		rows, err := model.GetChatSyncSessions(env.userID, []string{"big"})
		require.NoError(t, err)
		assert.Empty(t, rows)
	})
}

func TestChatSyncReadAfterDisable(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", chatSession("rev", "A", ""))["rev"]["status"])
		cfg := operation_setting.GetObjectStorageSetting()
		cfg.SyncEnabled = false
		for _, enabled := range []bool{true, false} {
			cfg.Enabled = enabled
			cfg.SyncEnabled = !enabled
			status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"rev"}})
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, "A", body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
		}
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", chatSession("rev", "B", chatSyncHash("A")))["rev"]["status"])
		rows, err := model.GetChatSyncSessions(env.userID, []string{"rev"})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, model.StorageDatabase, rows[0].Storage)
		assert.Equal(t, "B", string(rows[0].Content))
		cfg.Enabled = true
		require.NoError(t, service.MoveContentToObjects(t.Context(), time.Now().Add(time.Minute)))
		require.NoError(t, service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now()))
		status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"rev"}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, "B", body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
	})
}

func TestChatSyncExpiredIntentCannotReplaceNewUpload(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		data, sha := gzipText(t, "same")
		session := map[string]any{"session_id": "retry", "object_sha256": sha, "object_size": len(data), "content_hash": chatSyncHash("same"), "original_size": 4}
		upload := func() string {
			status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{session}})
			require.Equal(t, http.StatusOK, status, body)
			intent := body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
			code, _ := sendSigned(t, intent["upload"].(map[string]any), data)
			require.Equal(t, http.StatusOK, code)
			return intent["generation"].(string)
		}
		first := upload()
		count, err := model.QueueExpiredObjectUploads(time.Now().Add(2*time.Hour).Unix(), 10)
		require.NoError(t, err)
		require.Equal(t, 1, count)
		next := upload()
		require.NotEqual(t, first, next)
		session["generation"] = first
		assert.Equal(t, chatSyncMissing, env.upload(t, env.userJWT, "Phone", session)["retry"]["status"])
		session["generation"] = next
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", session)["retry"]["status"])
		require.NoError(t, service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now().Add(3*time.Hour)))
		assert.Len(t, bucket.keys(), 1)
		status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"retry"}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, "same", body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
	})
}

func TestChatSyncDirectCommitChecksObjectContent(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		content := strings.Repeat("é", operation_setting.ChatSyncMaxSessionBytes/2)
		data, sha := gzipText(t, content)
		write := map[string]any{"session_id": "boundary", "object_sha256": sha, "object_size": len(data), "content_hash": chatSyncHash(content), "original_size": len(content) + 1}
		intent := func() map[string]any {
			status, resp := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{write}})
			require.Equal(t, http.StatusOK, status, resp)
			return resp["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		}
		assert.Equal(t, chatSyncTooLarge, intent()["status"])
		write["original_size"] = len(content)
		signed := intent()
		code, _ := sendSigned(t, signed["upload"].(map[string]any), data)
		require.Equal(t, http.StatusOK, code)
		write["generation"] = signed["generation"]
		commit := func() any { return env.upload(t, env.userJWT, "Phone", write)["boundary"]["status"] }
		write["object_size"] = len(data) - 1
		assert.Equal(t, chatSyncMissing, commit())
		write["object_size"] = len(data)
		write["content_hash"] = chatSyncHash("wrong content")
		assert.Equal(t, chatSyncMissing, commit())
		write["content_hash"] = chatSyncHash(content)
		write["original_size"] = len(content) / 2 // character count instead of UTF-8 bytes
		assert.Equal(t, chatSyncMissing, commit())
		write["original_size"] = len(content)
		require.Equal(t, model.ChatSyncSaved, commit())
		require.Equal(t, model.ChatSyncUnchanged, commit())
		write["content_hash"] = chatSyncHash("wrong content")
		assert.Equal(t, chatSyncMissing, commit(), "retries must still check the content hash")
		assert.Equal(t, 1, bucket.downloads, "reuse the verified size and hash of this generation")
		rows, err := model.GetChatSyncSessions(env.userID, []string{"boundary"})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.EqualValues(t, len(data), rows[0].Size)
		assert.Equal(t, chatSyncHash(content), rows[0].ContentHash)
		bucket.mu.Lock()
		delete(bucket.objects, rows[0].ObjectKey)
		bucket.mu.Unlock()
		write["content_hash"] = chatSyncHash(content)
		assert.Equal(t, chatSyncMissing, commit(), "a cached digest does not prove the object still exists")
	})
}

func TestChatSyncMalformedUploadDoesNotSuppressCorrection(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		wrong, _ := gzipText(t, "first")
		valid, _ := gzipText(t, "later")
		for id, data := range map[string][]byte{"wrong-hash": wrong, "broken-gzip": valid[:len(valid)-1]} {
			write := map[string]any{
				"session_id": id, "name": "Chat " + id, "object_sha256": chatSyncHash(string(data)),
				"object_size": len(data), "content_hash": chatSyncHash("later"), "original_size": len("later"),
			}
			status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{write}})
			require.Equal(t, http.StatusOK, status)
			intent := body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
			code, _ := sendSigned(t, intent["upload"].(map[string]any), data)
			require.Equal(t, http.StatusOK, code)
			write["generation"] = intent["generation"]
			assert.Equal(t, chatSyncMissing, env.upload(t, env.userJWT, "Phone", write)[id]["status"])
			require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", chatSession(id, "later", ""))[id]["status"])
			status, body = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{id}})
			require.Equal(t, http.StatusOK, status)
			assert.Equal(t, "later", body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
		}
	})
}

func TestChatSyncLegacyClientUploadsOnce(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		data, sha := gzipText(t, "hello")
		write := map[string]any{"session_id": "legacy", "name": "Chat legacy", "object_sha256": sha, "object_size": len(data), "content_hash": chatSyncHash("hello")}
		status, body := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{write}})
		require.Equal(t, http.StatusOK, status, body)
		intent := body["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		require.Equal(t, "upload", intent["status"])
		code, _ := sendSigned(t, intent["upload"].(map[string]any), data)
		require.Equal(t, http.StatusOK, code)
		// Legacy clients omit both generation and original_size. A missing
		// response would make them upload the whole conversation again.
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", write)["legacy"]["status"])
		var pending int64
		require.NoError(t, model.DB.Model(&model.ObjectUpload{}).Count(&pending).Error)
		assert.Zero(t, pending)
		assert.Len(t, bucket.keys(), 1)
	})
}

func TestChatSyncLegacyOversizeAndMissingBatch(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		content := strings.Repeat("x", operation_setting.ChatSyncMaxSessionBytes+1)
		data, sha := gzipText(t, content)
		key := objectstore.SyncSessionKey(env.userID, "legacy", sha)
		bucket.mu.Lock()
		bucket.objects[key] = data
		bucket.modified[key] = time.Now()
		bucket.mu.Unlock()
		require.NoError(t, model.DB.Create(&model.ChatSyncSession{UserId: env.userID, SessionId: "legacy", Storage: model.StorageObject, ObjectKey: key, Size: int64(len(data)), ContentHash: chatSyncHash(content)}).Error)
		require.NoError(t, model.DB.Create(&model.ChatSyncSession{UserId: env.userID, SessionId: "gone", Storage: model.StorageObject, ObjectKey: objectstore.SyncSessionKey(env.userID, "gone", sha), Size: int64(len(data)), ContentHash: chatSyncHash(content)}).Error)
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", chatSession("ok", "intact", ""))["ok"]["status"])
		status, resp := env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"legacy", "gone", "ok"}})
		require.Equal(t, http.StatusOK, status)
		items := resp["data"].(map[string]any)["sessions"].([]any)
		require.Len(t, items, 3)
		byID := map[string]map[string]any{}
		for _, v := range items {
			item := v.(map[string]any)
			byID[item["session_id"].(string)] = item
		}
		assert.Equal(t, chatSyncHash(content), chatSyncHash(byID["legacy"]["content"].(string)))
		assert.Equal(t, "intact", byID["ok"]["content"])
		assert.Equal(t, "unavailable", byID["gone"]["status"])
		assert.NotContains(t, byID["gone"], "content")
	})
}

func TestChatSyncCommittedObjectSkipsDownloadAndQuotaStaysPerSession(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		content := "hello from the phone"
		data, sha := gzipText(t, content)
		write := map[string]any{"session_id": "kept", "name": "Kept", "object_sha256": sha, "object_size": len(data), "content_hash": chatSyncHash(content), "original_size": len(content)}
		status, resp := env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{write}})
		require.Equal(t, http.StatusOK, status, resp)
		signed := resp["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		code, _ := sendSigned(t, signed["upload"].(map[string]any), data)
		require.Equal(t, http.StatusOK, code)
		write["generation"] = signed["generation"]
		require.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", write)["kept"]["status"])
		require.Equal(t, 1, bucket.downloads)

		// A restart or an expired digest must not turn a committed object
		// into another billable download.
		chatSyncDigests.Purge()
		assert.Equal(t, model.ChatSyncUnchanged, env.upload(t, env.userJWT, "Phone", write)["kept"]["status"])
		write["name"], write["base_hash"] = "Renamed", chatSyncHash(content)
		assert.Equal(t, model.ChatSyncSaved, env.upload(t, env.userJWT, "Phone", write)["kept"]["status"])
		assert.Equal(t, 1, bucket.downloads)

		// Running out of transfer allowance stops one session, not the
		// batch: sessions already saved keep their results.
		settings := operation_setting.GetObjectStorageSetting()
		settings.DailyDownloadMegabytesPerUser = 0
		other, otherSha := gzipText(t, "another chat")
		fresh := map[string]any{"session_id": "fresh", "object_sha256": otherSha, "object_size": len(other), "content_hash": chatSyncHash("another chat"), "original_size": len("another chat")}
		status, resp = env.do(t, http.MethodPost, "/api/user/chat-sessions/intent", env.userJWT, map[string]any{"sessions": []any{fresh}})
		require.Equal(t, http.StatusOK, status, resp)
		signed = resp["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)
		code, _ = sendSigned(t, signed["upload"].(map[string]any), other)
		require.Equal(t, http.StatusOK, code)
		fresh["generation"] = signed["generation"]
		results := env.upload(t, env.userJWT, "Phone", chatSession("legacy", "typed on an old client", ""), fresh)
		assert.Equal(t, model.ChatSyncSaved, results["legacy"]["status"])
		assert.Equal(t, model.ChatSyncLimited, results["fresh"]["status"])
	})
}
