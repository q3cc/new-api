package controller

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func playgroundTestMessage(key, content string) map[string]any {
	return map[string]any{"key": key, "from": "user", "status": "complete", "versions": []any{map[string]any{"id": key + "-v", "content": content}}}
}

func playgroundTestDocument(messages ...map[string]any) map[string]any {
	list := []any{}
	for _, message := range messages {
		list = append(list, message)
	}
	return map[string]any{"messages": list, "config": map[string]any{"model": "gpt-test"}, "parameterEnabled": map[string]any{}, "draft": ""}
}

// playgroundTestSegment packs messages the way the web client does.
func playgroundTestSegment(t *testing.T, messages ...map[string]any) (map[string]any, []byte) {
	t.Helper()
	parts := make([]string, 0, len(messages))
	for _, message := range messages {
		raw, err := common.Marshal(message)
		require.NoError(t, err)
		parts = append(parts, string(raw))
	}
	raw := "[" + strings.Join(parts, ",") + "]"
	packed, objectSha := gzipText(t, raw)
	hash := sha256.Sum256([]byte(raw))
	return map[string]any{"hash": hex.EncodeToString(hash[:]), "sha256": objectSha, "size": len(packed), "bytes": len(raw)}, packed
}

func playgroundTestMessages(t *testing.T, detail map[string]any) []string {
	t.Helper()
	keys := []string{}
	for _, message := range detail["document"].(map[string]any)["messages"].([]any) {
		keys = append(keys, message.(map[string]any)["key"].(string))
	}
	return keys
}

func TestPlaygroundObjectStorage(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		ctx := t.Context()
		path := "/api/playground/conversations"
		get := func(id int64, query string) map[string]any {
			status, response := env.do(t, http.MethodGet, fmt.Sprintf("%s/%d%s", path, id, query), env.userJWT, nil)
			require.Equal(t, http.StatusOK, status, response)
			return response["data"].(map[string]any)
		}
		intent := func(id int64, segments ...map[string]any) map[string]map[string]any {
			status, response := env.do(t, http.MethodPost, fmt.Sprintf("%s/%d/segments/intent", path, id), env.userJWT, map[string]any{"segments": segments})
			require.Equal(t, http.StatusOK, status, response)
			byHash := map[string]map[string]any{}
			for _, item := range response["data"].(map[string]any)["segments"].([]any) {
				byHash[item.(map[string]any)["hash"].(string)] = item.(map[string]any)
			}
			return byHash
		}
		commit := func(id int64, revision float64, operation string, segments ...map[string]any) (int, map[string]any) {
			list := []any{}
			for _, segment := range segments {
				list = append(list, segment)
			}
			return env.do(t, http.MethodPut, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
				"operation_id": operation, "revision": revision, "title": "Notes", "document": playgroundTestDocument(), "segments": list,
			})
		}

		// A new conversation moves to the bucket; an older client still
		// reads it whole, and a newer one gets the segment list.
		first, second := playgroundTestMessage("m1", "hello"), playgroundTestMessage("m2", "world")
		status, response := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{
			"operation_id": "create-operation-0001", "title": "Notes", "document": playgroundTestDocument(first, second),
		})
		require.Equal(t, http.StatusOK, status, response)
		created := response["data"].(map[string]any)
		id := int64(created["id"].(float64))
		assert.Equal(t, "s3", created["storage"])
		prefix := model.PlaygroundConversationPrefix(env.userID, id)
		require.Len(t, bucket.keys(), 1)
		assert.True(t, strings.HasPrefix(bucket.keys()[0], prefix+"seg/"))
		assert.Equal(t, []string{"m1", "m2"}, playgroundTestMessages(t, get(id, "")))
		manifest := get(id, "?segments=1")
		assert.Empty(t, manifest["document"].(map[string]any)["messages"])
		assert.Equal(t, "gpt-test", manifest["document"].(map[string]any)["config"].(map[string]any)["model"])
		listed := manifest["segments"].([]any)
		require.Len(t, listed, 1)
		firstSegment := listed[0].(map[string]any)

		// A listed segment downloads through a signed link.
		status, response = env.do(t, http.MethodPost, fmt.Sprintf("%s/%d/segments/sign", path, id), env.userJWT, map[string]any{"hashes": []string{firstSegment["hash"].(string)}})
		require.Equal(t, http.StatusOK, status, response)
		code, packed := sendSigned(t, response["data"].(map[string]any)["downloads"].(map[string]any)[firstSegment["hash"].(string)].(map[string]any), nil)
		require.Equal(t, http.StatusOK, code)
		reader, err := gzip.NewReader(bytes.NewReader(packed))
		require.NoError(t, err)
		raw, err := io.ReadAll(reader)
		require.NoError(t, err)
		sum := sha256.Sum256(raw)
		assert.Equal(t, firstSegment["hash"], hex.EncodeToString(sum[:]))
		status, _ = env.do(t, http.MethodPost, fmt.Sprintf("%s/%d/segments/sign", path, id), env.userJWT, map[string]any{"hashes": []string{strings.Repeat("a", 64)}})
		assert.Equal(t, http.StatusConflict, status, "only listed segments are signed")

		// A client uploads the new tail itself and commits the list; the
		// listed segment is answered as it is stored.
		third := playgroundTestMessage("m3", "again")
		tail, tailBytes := playgroundTestSegment(t, third)
		intents := intent(id, firstSegment, tail)
		assert.Equal(t, "exists", intents[firstSegment["hash"].(string)]["status"])
		upload := intents[tail["hash"].(string)]
		require.Equal(t, "upload", upload["status"])
		code, _ = sendSigned(t, upload["upload"].(map[string]any), append([]byte{}, tailBytes[:len(tailBytes)-1]...))
		assert.NotEqual(t, http.StatusOK, code, "the bucket refuses bytes other than the signed ones")
		missing, _ := playgroundTestSegment(t, playgroundTestMessage("m9", "never uploaded"))
		status, response = commit(id, 1, "commit-operation-0001", firstSegment, missing)
		assert.Equal(t, http.StatusConflict, status)
		assert.Equal(t, "SEGMENT_MISSING", response["code"])
		code, _ = sendSigned(t, upload["upload"].(map[string]any), tailBytes)
		require.Equal(t, http.StatusOK, code)
		status, response = commit(id, 1, "commit-operation-0002", firstSegment, tail)
		require.Equal(t, http.StatusOK, status, response)
		assert.Equal(t, float64(2), response["data"].(map[string]any)["revision"])
		status, _ = commit(id, 1, "commit-operation-0002", firstSegment, tail)
		assert.Equal(t, http.StatusOK, status, "a replayed commit succeeds")
		assert.Equal(t, []string{"m1", "m2", "m3"}, playgroundTestMessages(t, get(id, "")))
		// Replay across a lost response, this time with a whole document
		// and a different segment boundary from the original manifest.
		replay := map[string]any{"operation_id": "commit-operation-0002", "revision": 1, "title": "Notes", "document": playgroundTestDocument(first, second, third)}
		status, response = env.do(t, http.MethodPut, fmt.Sprintf("%s/%d", path, id), env.userJWT, replay)
		require.Equal(t, http.StatusOK, status, response)
		assert.EqualValues(t, 2, response["data"].(map[string]any)["revision"])
		replay["document"] = playgroundTestDocument(first, third, second)
		status, _ = env.do(t, http.MethodPut, fmt.Sprintf("%s/%d", path, id), env.userJWT, replay)
		assert.Equal(t, http.StatusConflict, status)

		// A segment uploaded too long ago is no longer taken: the cleanup
		// may already be removing it.
		late, lateBytes := playgroundTestSegment(t, playgroundTestMessage("m4", "late"))
		code, _ = sendSigned(t, intent(id, late)[late["hash"].(string)]["upload"].(map[string]any), lateBytes)
		require.Equal(t, http.StatusOK, code)
		for _, key := range bucket.keys() {
			if strings.HasSuffix(key, late["hash"].(string)+".json.gz") {
				bucket.age(key, 2*time.Hour)
			}
		}
		status, response = commit(id, 2, "commit-operation-0003", firstSegment, tail, late)
		assert.Equal(t, http.StatusConflict, status)
		assert.Equal(t, "SEGMENT_MISSING", response["code"])

		// An older client's patch over a conversation in the bucket is read,
		// merged and stored there by the server.
		status, response = env.do(t, http.MethodPatch, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
			"operation_id": "patch-operation-0001", "revision": 2, "patch": map[string]any{"draft": "typing"},
			"messages": map[string]any{"keep": 1, "append": []any{playgroundTestMessage("m5", "replaced")}},
		})
		require.Equal(t, http.StatusOK, status, response)
		assert.Equal(t, "s3", response["data"].(map[string]any)["storage"])
		whole := get(id, "")
		assert.Equal(t, []string{"m1", "m5"}, playgroundTestMessages(t, whole))
		assert.Equal(t, "typing", whole["document"].(map[string]any)["draft"])

		// The sweep removes segments nothing lists once they are old enough;
		// the uncommitted upload goes with its expired upload record.
		before := len(bucket.keys())
		require.NoError(t, service.SweepPlaygroundSegments(ctx, objectstore.Current(), time.Now()))
		assert.Len(t, bucket.keys(), before, "recent segments stay")
		bucket.age(prefix, 25*time.Hour)
		require.NoError(t, service.SweepPlaygroundSegments(ctx, objectstore.Current(), time.Now()))
		assert.Len(t, bucket.keys(), len(get(id, "?segments=1")["segments"].([]any)))
		require.NoError(t, service.RemoveExpiredObjectUploads(ctx, objectstore.Current(), time.Now().Add(3*time.Hour)))
		assert.Equal(t, []string{"m1", "m5"}, playgroundTestMessages(t, get(id, "")), "listed segments survive the cleanup")

		// Deleting the conversation queues its whole prefix.
		status, _ = env.do(t, http.MethodDelete, fmt.Sprintf("%s/%d", path, id), env.userJWT, nil)
		require.Equal(t, http.StatusOK, status)
		require.NoError(t, service.RunObjectDeletions(ctx, objectstore.Current(), time.Now()))
		assert.Empty(t, bucket.keys())

		// Content stored before the bucket was in use moves there.
		settings := operation_setting.GetObjectStorageSetting()
		settings.PlaygroundEnabled, settings.SyncEnabled = false, false
		status, response = env.do(t, http.MethodPost, path, env.userJWT, map[string]any{
			"operation_id": "create-operation-0002", "title": "Old", "document": playgroundTestDocument(first),
		})
		require.Equal(t, http.StatusOK, status, response)
		old := int64(response["data"].(map[string]any)["id"].(float64))
		assert.Equal(t, "db", response["data"].(map[string]any)["storage"])
		session := model.ChatSyncSession{UserId: env.userID, SessionId: "legacy-session", Name: "Old chat", Content: "old content",
			ContentHash: chatSyncHash("old content"), Size: 11, Storage: model.StorageDatabase, CreatedAt: 1, UpdatedAt: 1}
		require.NoError(t, model.DB.Create(&session).Error)
		settings.PlaygroundEnabled, settings.SyncEnabled = true, true
		require.NoError(t, service.MoveContentToObjects(ctx, time.Now().Add(time.Minute)))
		moved := get(old, "")
		assert.Equal(t, "s3", moved["storage"])
		assert.Equal(t, float64(1), moved["revision"], "moving does not change the revision")
		assert.Equal(t, []string{"m1"}, playgroundTestMessages(t, moved))
		require.NoError(t, model.DB.First(&session, session.Id).Error)
		assert.Equal(t, model.StorageObject, session.Storage)
		assert.Empty(t, session.Content)
		status, response = env.do(t, http.MethodPost, "/api/user/chat-sessions/fetch", env.userJWT, map[string]any{"session_ids": []string{"legacy-session"}})
		require.Equal(t, http.StatusOK, status, response)
		assert.Equal(t, "old content", response["data"].(map[string]any)["sessions"].([]any)[0].(map[string]any)["content"])
	})
}

func TestPlaygroundRetryAcrossStorageFormats(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		path := "/api/playground/conversations"
		status, body := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{"operation_id": "create-conversation-review", "title": "Notes", "document": playgroundTestDocument()})
		require.Equal(t, http.StatusOK, status, body)
		id := int64(body["data"].(map[string]any)["id"].(float64))
		path += fmt.Sprintf("/%d", id)
		one, two := playgroundTestMessage("m1", "hello"), playgroundTestMessage("m2", "world")
		doc := playgroundTestDocument(one, two)
		write := map[string]any{"operation_id": "save-conversation-review", "revision": 1, "title": "Notes", "document": doc}
		status, body = env.do(t, http.MethodPut, path, env.userJWT, write)
		require.Equal(t, http.StatusOK, status, body)
		segments, err := model.GetPlaygroundSegments(env.userID, id)
		require.NoError(t, err)
		require.Len(t, segments, 1)
		write["document"] = playgroundTestDocument()
		write["segments"] = segments
		status, body = env.do(t, http.MethodPut, path, env.userJWT, write)
		require.Equal(t, http.StatusOK, status, body)
		assert.EqualValues(t, 2, body["data"].(map[string]any)["revision"])
		// Different upload details do not alter the logical message list.
		segments[0].Generation = ""
		segments[0].Sha256 = strings.Repeat("c", 64)
		segments[0].Size++
		status, body = env.do(t, http.MethodPut, path, env.userJWT, write)
		require.Equal(t, http.StatusOK, status, body)
		// The same messages can also be retried in two smaller parts.
		a, _ := playgroundTestSegment(t, one)
		b, _ := playgroundTestSegment(t, two)
		write["segments"] = []any{a, b}
		status, body = env.do(t, http.MethodPut, path, env.userJWT, write)
		require.Equal(t, http.StatusOK, status, body)
		write["segments"] = []any{b, a}
		status, _ = env.do(t, http.MethodPut, path, env.userJWT, write)
		require.Equal(t, http.StatusConflict, status)
		write["segments"] = segments
		altered := playgroundTestDocument()
		altered["draft"] = "new draft"
		write["document"] = altered
		status, _ = env.do(t, http.MethodPut, path, env.userJWT, write)
		assert.Equal(t, http.StatusConflict, status)
		write["document"] = playgroundTestDocument()
		write["title"] = "Other title"
		status, _ = env.do(t, http.MethodPut, path, env.userJWT, write)
		assert.Equal(t, http.StatusConflict, status)
	})
}

func TestPlaygroundReadAfterDisable(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		path := "/api/playground/conversations"
		doc := playgroundTestDocument(playgroundTestMessage("m1", "keep"))
		status, resp := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{"operation_id": "create-operation-before-disable", "title": "Notes", "document": doc})
		require.Equal(t, http.StatusOK, status, resp)
		path += fmt.Sprintf("/%d", int64(resp["data"].(map[string]any)["id"].(float64)))
		cfg := operation_setting.GetObjectStorageSetting()
		cfg.PlaygroundEnabled = false
		// A tab that was already open must fall back to a complete save, even
		// for a commit of an empty manifest which needs no upload intent.
		status, resp = env.do(t, http.MethodPut, path, env.userJWT, map[string]any{"operation_id": "save-disabled-00001", "revision": 1, "title": "Notes", "document": playgroundTestDocument(), "segments": []any{}})
		require.Equal(t, http.StatusConflict, status, resp)
		assert.Equal(t, "OBJECT_STORAGE_DISABLED", resp["code"])
		cfg.PlaygroundEnabled = true
		cfg.Enabled = false
		status, resp = env.do(t, http.MethodGet, path+"?segments=1", env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, resp)
		segments := resp["data"].(map[string]any)["segments"].([]any)
		hash := segments[0].(map[string]any)["hash"].(string)
		status, resp = env.do(t, http.MethodPost, path+"/segments/sign", env.userJWT, map[string]any{"hashes": []string{hash}})
		require.Equal(t, http.StatusOK, status, resp)
		status, resp = env.do(t, http.MethodPost, path+"/segments/intent", env.userJWT, map[string]any{"segments": segments})
		require.Equal(t, http.StatusConflict, status, resp)
		assert.Equal(t, "OBJECT_STORAGE_DISABLED", resp["code"])
		status, resp = env.do(t, http.MethodGet, path, env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, resp)
		assert.Equal(t, []string{"m1"}, playgroundTestMessages(t, resp["data"].(map[string]any)))
		status, resp = env.do(t, http.MethodPatch, path, env.userJWT, map[string]any{"operation_id": "edit-operation-after-disable", "revision": 1, "patch": map[string]any{"draft": "edit"}})
		require.Equal(t, http.StatusOK, status, resp)
		assert.Equal(t, "db", resp["data"].(map[string]any)["storage"])
		require.NoError(t, service.MoveContentToObjects(t.Context(), time.Now().Add(time.Minute)))
		assert.Len(t, bucket.keys(), 1)
		cfg.Enabled = true
		require.NoError(t, service.MoveContentToObjects(t.Context(), time.Now().Add(time.Minute)))
		require.NoError(t, service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now()))
		assert.Len(t, bucket.keys(), 1)
		status, resp = env.do(t, http.MethodGet, path, env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, resp)
		assert.Equal(t, []string{"m1"}, playgroundTestMessages(t, resp["data"].(map[string]any)))
		assert.Equal(t, "edit", resp["data"].(map[string]any)["document"].(map[string]any)["draft"])
	})
}

func TestPlaygroundSweepKeepsOnlyCurrentGeneration(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		path := "/api/playground/conversations"
		first := playgroundTestDocument(playgroundTestMessage("m1", "A"))
		status, body := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{"operation_id": "create-before-revert", "title": "Notes", "document": first})
		require.Equal(t, http.StatusOK, status, body)
		id := int64(body["data"].(map[string]any)["id"].(float64))
		path += fmt.Sprintf("/%d", id)
		for i, doc := range []map[string]any{playgroundTestDocument(playgroundTestMessage("m2", "B")), first} {
			status, body = env.do(t, http.MethodPut, path, env.userJWT, map[string]any{"operation_id": fmt.Sprintf("operation-revert-%d", i), "revision": i + 1, "title": "Notes", "document": doc})
			require.Equal(t, http.StatusOK, status, body)
		}
		require.Len(t, bucket.keys(), 3)
		bucket.age(model.PlaygroundConversationPrefix(env.userID, id), 25*time.Hour)
		require.NoError(t, service.SweepPlaygroundSegments(t.Context(), objectstore.Current(), time.Now()))
		assert.Len(t, bucket.keys(), 1)
		status, body = env.do(t, http.MethodGet, path, env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"m1"}, playgroundTestMessages(t, body["data"].(map[string]any)))
	})
}

func TestPlaygroundFailedMoveLeavesNothingBehind(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		settings := operation_setting.GetObjectStorageSetting()
		settings.PlaygroundEnabled = false
		large := strings.Repeat("x", 200*1024)
		status, body := env.do(t, http.MethodPost, "/api/playground/conversations", env.userJWT, map[string]any{
			"operation_id": "create-before-move", "title": "Old",
			"document": playgroundTestDocument(playgroundTestMessage("m1", large), playgroundTestMessage("m2", large)),
		})
		require.Equal(t, http.StatusOK, status, body)
		id := int64(body["data"].(map[string]any)["id"].(float64))
		// The sweep only looks at conversations written in the last days.
		require.NoError(t, model.DB.Model(&model.PlaygroundConversation{}).Where("id = ?", id).
			UpdateColumn("update_time", time.Now().Add(-30*24*time.Hour).UnixMilli()).Error)
		settings.PlaygroundEnabled = true
		puts := 0
		bucket.failPut = func() bool { puts++; return puts%2 == 0 }
		for range 3 {
			require.Error(t, service.MoveContentToObjects(t.Context(), time.Now().Add(time.Minute)))
		}
		bucket.failPut = nil
		require.NoError(t, service.MoveContentToObjects(t.Context(), time.Now().Add(time.Minute)))
		require.NoError(t, service.RemoveExpiredObjectUploads(t.Context(), objectstore.Current(), time.Now().Add(2*time.Hour)))
		segments, err := model.GetPlaygroundSegments(env.userID, id)
		require.NoError(t, err)
		assert.Len(t, segments, 2)
		assert.Len(t, bucket.keys(), 2, "only the listed segments stay")
	})
}

func TestPlaygroundDeletionAfterRollbackClearsBucket(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		require.NoError(t, model.DB.AutoMigrate(&model.ExternalIdentityClaim{}, &model.Token{}))
		bucket := useFakeBucket(t)
		settings := operation_setting.GetObjectStorageSetting()
		// Replaces a segment in the bucket, then saves back to the database.
		rollBack := func(name string) string {
			path := "/api/playground/conversations"
			status, body := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{"operation_id": "create-rollback-" + name, "title": "Notes", "document": playgroundTestDocument(playgroundTestMessage("m1", "first"))})
			require.Equal(t, http.StatusOK, status, body)
			path += fmt.Sprintf("/%d", int64(body["data"].(map[string]any)["id"].(float64)))
			for revision, text := range []string{"second", "third"} {
				settings.Enabled = revision == 0
				status, body = env.do(t, http.MethodPut, path, env.userJWT, map[string]any{"operation_id": fmt.Sprintf("save-rollback-%s-%d", name, revision), "revision": revision + 1, "title": "Notes", "document": playgroundTestDocument(playgroundTestMessage("m1", text))})
				require.Equal(t, http.StatusOK, status, body)
			}
			require.Equal(t, "db", body["data"].(map[string]any)["storage"])
			require.NotEmpty(t, bucket.keys())
			return path
		}
		path := rollBack("conversation")
		status, body := env.do(t, http.MethodDelete, path, env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, body)
		settings.Enabled = true
		require.NoError(t, service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now()))
		assert.Empty(t, bucket.keys(), "deleting the conversation")

		rollBack("account")
		_, err := (&model.User{Id: env.userID}).HardDelete()
		require.NoError(t, err)
		settings.Enabled = true
		require.NoError(t, service.RunObjectDeletions(t.Context(), objectstore.Current(), time.Now()))
		assert.Empty(t, bucket.keys(), "deleting the account")
	})
}

func TestPlaygroundPatchRetryKeepsMessageBytes(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		settings := operation_setting.GetObjectStorageSetting()
		message := `{"key":"m1","from":"user","status":"complete","versions":[{"id":"v1","content":"a < b && c > d"}]}`
		document := func(messages string) string {
			return `{"messages":[` + messages + `],"config":{"model":"gpt-test"},"parameterEnabled":{},"draft":"<b>"}`
		}
		for _, enabled := range []bool{false, true} {
			settings.PlaygroundEnabled = enabled
			for name, order := range map[string][2]string{"put-patch": {http.MethodPut, http.MethodPatch}, "patch-put": {http.MethodPatch, http.MethodPut}} {
				operation := fmt.Sprintf("retry-%s-operation-%t", name, enabled)
				status, body := env.do(t, http.MethodPost, "/api/playground/conversations", env.userJWT, map[string]any{"operation_id": "create-" + operation, "title": "Notes", "document": common.RawMessage(document(""))})
				require.Equal(t, http.StatusOK, status, body)
				path := fmt.Sprintf("/api/playground/conversations/%d", int64(body["data"].(map[string]any)["id"].(float64)))
				requests := map[string]string{
					http.MethodPut:   fmt.Sprintf(`{"operation_id":%q,"revision":1,"title":"Notes","document":%s}`, operation, document(message)),
					http.MethodPatch: fmt.Sprintf(`{"operation_id":%q,"revision":1,"patch":{"draft":"<b>"},"messages":{"keep":0,"append":[%s]}}`, operation, message),
				}
				for _, method := range order {
					// Sent as written: the test client would escape < and >.
					request := httptest.NewRequest(method, path, strings.NewReader(requests[method]))
					request.Header.Set("Authorization", "Bearer "+env.userJWT)
					recorder := httptest.NewRecorder()
					env.router.ServeHTTP(recorder, request)
					assert.Equal(t, http.StatusOK, recorder.Code, "%s %s: %s", operation, method, recorder.Body.String())
				}
			}
		}
	})
}

func TestPlaygroundPatchReplayFromEscapedLegacyDocument(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		settings := operation_setting.GetObjectStorageSetting()
		for _, enabled := range []bool{false, true} {
			settings.PlaygroundEnabled = enabled
			status, body := env.do(t, http.MethodPost, "/api/playground/conversations", env.userJWT, map[string]any{
				"operation_id": fmt.Sprintf("create-legacy-patch-%t", enabled), "title": "Legacy", "document": playgroundTestDocument(),
			})
			require.Equal(t, http.StatusOK, status, body)
			path := fmt.Sprintf("/api/playground/conversations/%d", int64(body["data"].(map[string]any)["id"].(float64)))
			message := `{"key":"m1","from":"user","status":"complete","versions":[{"id":"v1","content":"a < b && c > d"}]}`
			patch := `{"operation_id":"legacy-patch-operation","revision":1,"messages":{"keep":0,"append":[` + message + `]}}`
			whole := `{"operation_id":"legacy-patch-operation","revision":1,"title":"Legacy","document":{"messages":[` + message + `],"config":{"model":"gpt-test"},"parameterEnabled":{},"draft":""}}`
			// The old PATCH encoder persisted the HTML-escaped form.
			escaped, err := common.Marshal(common.RawMessage(patch))
			require.NoError(t, err)
			require.Contains(t, string(escaped), `\u003c`)
			send := func(method, raw string) int {
				request := httptest.NewRequest(method, path, strings.NewReader(raw))
				request.Header.Set("Authorization", "Bearer "+env.userJWT)
				request.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				env.router.ServeHTTP(recorder, request)
				return recorder.Code
			}
			require.Equal(t, http.StatusOK, send(http.MethodPatch, string(escaped)))
			assert.Equal(t, http.StatusOK, send(http.MethodPatch, patch))
			assert.Equal(t, http.StatusConflict, send(http.MethodPatch, strings.Replace(patch, "a < b", "a > b", 1)))
			assert.Equal(t, http.StatusOK, send(http.MethodPut, whole))
			assert.Equal(t, http.StatusConflict, send(http.MethodPut, strings.Replace(whole, "a < b", "a > b", 1)))
		}
	})
}

func TestPlaygroundAccountDeleteRepeatsPrefixCleanupAfterMigration(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		require.NoError(t, model.DB.AutoMigrate(&model.ExternalIdentityClaim{}, &model.Token{}))
		bucket := useFakeBucket(t)
		settings := operation_setting.GetObjectStorageSetting()
		settings.PlaygroundEnabled = false
		status, body := env.do(t, http.MethodPost, "/api/playground/conversations", env.userJWT, map[string]any{
			"operation_id": "create-before-account-delete", "title": "Old",
			"document": playgroundTestDocument(playgroundTestMessage("m1", "old")),
		})
		require.Equal(t, http.StatusOK, status, body)
		id := int64(body["data"].(map[string]any)["id"].(float64))

		started := make(chan struct{})
		startedPut := sync.OnceFunc(func() { close(started) })
		release := make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				startedPut()
				<-release
			}
			bucket.ServeHTTP(w, r)
		}))
		defer server.Close()
		defer finish()
		settings.Endpoint = server.URL
		settings.PlaygroundEnabled = true
		store := objectstore.Current()
		type moveResult struct {
			moved bool
			err   error
		}
		finished := make(chan moveResult, 1)
		go func() {
			moved, err := model.MovePlaygroundConversationToObjects(store, id)
			finished <- moveResult{moved: moved, err: err}
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("migration upload did not start")
		}
		_, err := (&model.User{Id: env.userID}).HardDelete()
		require.NoError(t, err)
		require.NoError(t, service.RunObjectDeletions(t.Context(), store, time.Now()))
		finish()
		result := <-finished
		require.NoError(t, result.err)
		require.False(t, result.moved)
		require.Len(t, bucket.keys(), 1, "the in-flight upload completes after the immediate prefix cleanup")

		// A second ordinary cleanup round must not consume the delayed task.
		require.NoError(t, service.RunObjectDeletions(t.Context(), store, time.Now().Add(10*time.Minute)))
		pending, err := model.PendingObjectDeletions()
		require.NoError(t, err)
		require.EqualValues(t, 1, pending)
		future := time.Now().Add(2 * time.Hour)
		require.NoError(t, service.RemoveExpiredObjectUploads(t.Context(), store, future))
		require.NoError(t, service.RunObjectDeletions(t.Context(), store, future))
		assert.Empty(t, bucket.keys(), "the delayed prefix cleanup removes objects uploaded after account deletion")
		pending, err = model.PendingObjectDeletions()
		require.NoError(t, err)
		assert.Zero(t, pending)
	})
}

// TestPlaygroundCommitVerifiesSegmentContents checks that a segment commit is
// held to what the server reads from the bucket, not to what the client says.
func TestPlaygroundCommitVerifiesSegmentContents(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		path := "/api/playground/conversations"
		status, response := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{
			"operation_id": "verify-create-000001", "title": "Notes", "document": playgroundTestDocument(playgroundTestMessage("m1", "hello")),
		})
		require.Equal(t, http.StatusOK, status, response)
		id := int64(response["data"].(map[string]any)["id"].(float64))
		upload := func(segment map[string]any, packed []byte) {
			status, response := env.do(t, http.MethodPost, fmt.Sprintf("%s/%d/segments/intent", path, id), env.userJWT, map[string]any{"segments": []any{segment}})
			require.Equal(t, http.StatusOK, status, response)
			signed := response["data"].(map[string]any)["segments"].([]any)[0].(map[string]any)["upload"].(map[string]any)
			code, _ := sendSigned(t, signed, packed)
			require.Equal(t, http.StatusOK, code)
		}
		commit := func(operation string, segment map[string]any) (int, map[string]any) {
			return env.do(t, http.MethodPut, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
				"operation_id": operation, "revision": 1, "title": "Notes", "document": playgroundTestDocument(), "segments": []any{segment},
			})
		}

		// A segment that understates its uncompressed size is refused, so
		// the declared sizes bound what assembling the document reads.
		understated, packed := playgroundTestSegment(t, playgroundTestMessage("m2", strings.Repeat("x", 4096)))
		understated["bytes"] = 3
		upload(understated, packed)
		status, response = commit("verify-commit-000001", understated)
		assert.Equal(t, http.StatusConflict, status, response)
		assert.Equal(t, "SEGMENT_MISSING", response["code"])

		// Messages inside a segment meet the same rules as a whole document.
		invalid, packed := playgroundTestSegment(t, map[string]any{"key": "m3", "from": "robot", "status": "complete", "versions": []any{map[string]any{"id": "v", "content": "x"}}})
		upload(invalid, packed)
		status, response = commit("verify-commit-000002", invalid)
		assert.Equal(t, http.StatusBadRequest, status, response)
		duplicate, packed := playgroundTestSegment(t, playgroundTestMessage("m4", "a"), playgroundTestMessage("m4", "b"))
		upload(duplicate, packed)
		status, response = commit("verify-commit-000003", duplicate)
		assert.Equal(t, http.StatusBadRequest, status, response)

		// A retried commit reads the same objects again without spending
		// more of the allowance on them.
		valid, packed := playgroundTestSegment(t, playgroundTestMessage("m5", "fine"))
		upload(valid, packed)
		status, response = env.do(t, http.MethodPut, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
			"operation_id": "verify-commit-000004", "revision": 1, "title": "Notes", "document": playgroundTestDocument(), "segments": []any{valid, invalid},
		})
		require.Equal(t, http.StatusBadRequest, status, response)
		settings := operation_setting.GetObjectStorageSetting()
		previous := settings.DailyDownloadMegabytesPerUser
		settings.DailyDownloadMegabytesPerUser = 0
		t.Cleanup(func() { settings.DailyDownloadMegabytesPerUser = previous })
		status, response = commit("verify-commit-000005", valid)
		require.Equal(t, http.StatusOK, status, response)
	})
}

// TestPlaygroundServerReadsCountAgainstDownloadAllowance checks that every
// time the server assembles a conversation from the bucket, the download is
// counted, so repeated requests cannot read it for free.
func TestPlaygroundServerReadsCountAgainstDownloadAllowance(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		useFakeBucket(t)
		path := "/api/playground/conversations"
		status, response := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{
			"operation_id": "charge-create-000001", "title": "Notes", "document": playgroundTestDocument(playgroundTestMessage("m1", "hello")),
		})
		require.Equal(t, http.StatusOK, status, response)
		id := int64(response["data"].(map[string]any)["id"].(float64))
		require.Equal(t, "s3", response["data"].(map[string]any)["storage"])

		settings := operation_setting.GetObjectStorageSetting()
		previous := settings.DailyDownloadMegabytesPerUser
		settings.DailyDownloadMegabytesPerUser = 0
		t.Cleanup(func() { settings.DailyDownloadMegabytesPerUser = previous })

		// Another server, or this one after a restart, has to download it.
		model.ForgetPlaygroundDocuments()
		status, response = env.do(t, http.MethodPatch, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
			"operation_id": "charge-patch-0000001", "revision": 1, "patch": map[string]any{"draft": "typing"},
		})
		assert.Equal(t, http.StatusTooManyRequests, status, response)
		assert.Equal(t, "OBJECT_QUOTA_EXCEEDED", response["code"])
	})
}

// TestPlaygroundServerKeepsDocumentsItWrote checks that saving a conversation
// kept in the bucket does not download what this server just wrote there:
// autosaves would otherwise spend the whole document from the allowance each
// time.
func TestPlaygroundServerKeepsDocumentsItWrote(t *testing.T) {
	runClientDeviceDialects(t, func(t *testing.T, env *clientDeviceTestEnv) {
		bucket := useFakeBucket(t)
		path := "/api/playground/conversations"
		status, response := env.do(t, http.MethodPost, path, env.userJWT, map[string]any{
			"operation_id": "keep-create-0000001", "title": "Notes", "document": playgroundTestDocument(playgroundTestMessage("m1", "hello")),
		})
		require.Equal(t, http.StatusOK, status, response)
		id := int64(response["data"].(map[string]any)["id"].(float64))
		require.Equal(t, "s3", response["data"].(map[string]any)["storage"])

		for revision, operation := range []string{"keep-patch-00000001", "keep-patch-00000002"} {
			status, response = env.do(t, http.MethodPatch, fmt.Sprintf("%s/%d?return=meta", path, id), env.userJWT, map[string]any{
				"operation_id": operation, "revision": revision + 1, "messages": map[string]any{"keep": revision + 1, "append": []any{playgroundTestMessage(fmt.Sprintf("m%d", revision+2), "more")}},
			})
			require.Equal(t, http.StatusOK, status, response)
		}
		assert.Zero(t, bucket.downloads)

		status, response = env.do(t, http.MethodGet, fmt.Sprintf("%s/%d", path, id), env.userJWT, nil)
		require.Equal(t, http.StatusOK, status, response)
		document := response["data"].(map[string]any)["document"].(map[string]any)
		assert.Len(t, document["messages"], 3)
		assert.Zero(t, bucket.downloads)
	})
}
