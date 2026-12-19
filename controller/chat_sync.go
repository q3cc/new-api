package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/samber/hot"
)

// A client moves sessions in batches: at most this many per request, and an
// upload body of at most chatSyncUploadLimit bytes.
const (
	chatSyncBatchSessions = 100
	chatSyncUploadLimit   = 16 << 20
	// Allow gzip overhead even for incompressible content at the logical limit.
	chatSyncObjectLimit = operation_setting.ChatSyncMaxSessionBytes + (64 << 10)
	// Older direct clients could save larger sessions. Keep a bounded recovery
	// path for those rows. Direct downloads remain available above this limit.
	chatSyncLegacyReadLimit = 16 << 20
)

// chatSyncIntentSessions bounds the uploads one intent request signs.
const chatSyncIntentSessions = 64

// TooLarge and Missing are reported per session; the other outcomes come from
// the model. Missing asks the client to resend missing or mismatched content.
const (
	chatSyncTooLarge    = "too_large"
	chatSyncMissing     = "missing"
	chatSyncUnavailable = "unavailable"
)

// Outcomes of an upload intent: the client must upload the object, or the
// cloud already holds it.
const (
	chatSyncIntentUpload = "upload"
	chatSyncIntentExists = "exists"
)

var (
	chatSyncSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	chatSyncSHA256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// chatSyncFetched is a fetched session: its Content, or for a session the
// bucket holds and a client that asked to download directly, a signed
// Download of the gzip object.
type chatSyncFetched struct {
	model.ChatSyncSession
	Status   string                     `json:"status,omitempty"`
	Content  *string                    `json:"content,omitempty"`
	Download *objectstore.SignedRequest `json:"download,omitempty"`
}

// ListChatSyncSessions returns the user's cloud sessions without content, plus
// usage and limits, so a client can tell which sessions to fetch.
func ListChatSyncSessions(c *gin.Context) {
	identity, ok := requireChatSync(c)
	if !ok {
		return
	}
	sessions, err := model.ListChatSyncSessions(identity.UserID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	count, bytes, err := model.ChatSyncUsage(identity.UserID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	limits := chatSyncLimits()
	common.ApiSuccess(c, gin.H{
		// object_storage tells a client to upload to the bucket itself.
		"object_storage": objectstore.SyncStore() != nil,
		"sessions":       sessions,
		"usage":          gin.H{"sessions": count, "bytes": bytes},
		"limits": gin.H{
			"max_sessions":      limits.MaxSessions,
			"max_bytes":         limits.MaxBytes,
			"max_session_bytes": operation_setting.ChatSyncMaxSessionBytes,
			"max_object_bytes":  chatSyncObjectLimit,
			"batch_sessions":    chatSyncBatchSessions,
			"batch_bytes":       chatSyncUploadLimit,
		},
	})
}

// FetchChatSyncSessions returns the content of up to chatSyncBatchSessions
// named sessions. A client that sends direct gets signed downloads for the
// sessions the bucket holds; other clients get their content read here.
func FetchChatSyncSessions(c *gin.Context) {
	identity, ok := requireChatSync(c)
	if !ok {
		return
	}
	var request struct {
		SessionIDs []string `json:"session_ids"`
		Direct     bool     `json:"direct"`
	}
	if !decodeChatSyncRequest(c, 64<<10, &request) {
		return
	}
	if len(request.SessionIDs) == 0 || len(request.SessionIDs) > chatSyncBatchSessions {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Fetch between 1 and {{max}} sessions at a time", map[string]any{"max": chatSyncBatchSessions}))
		return
	}
	sessions, err := model.GetChatSyncSessions(identity.UserID, request.SessionIDs)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	store := objectstore.ReadStore()
	var charges []objectstore.ObjectCharge
	for _, session := range sessions {
		if session.Storage == model.StorageObject && store != nil {
			charges = append(charges, objectstore.ObjectCharge{Key: session.ObjectKey, Size: session.Size})
		}
	}
	if len(charges) > 0 && !chargeObjectTransfer(c, identity.UserID, objectstore.Download, charges, store) {
		return
	}
	items := make([]chatSyncFetched, 0, len(sessions))
	unavailable := 0
	for _, session := range sessions {
		item := chatSyncFetched{ChatSyncSession: session}
		switch {
		case session.Storage != model.StorageObject:
			content := string(session.Content)
			item.Content = &content
		case store == nil:
			item.Status = chatSyncUnavailable
			unavailable++
		case request.Direct:
			download, err := store.PresignGet(c.Request.Context(), session.ObjectKey)
			if err != nil {
				common.ApiError(c, err)
				return
			}
			item.Download = &download
		default:
			content, err := readChatSyncObject(c.Request.Context(), store, session.ObjectKey)
			switch {
			case errors.Is(err, objectstore.ErrTooLarge):
				item.Status = chatSyncTooLarge
			case err != nil:
				item.Status = chatSyncUnavailable
				unavailable++
			default:
				item.Content = &content
			}
		}
		item.ChatSyncSession.Content = ""
		items = append(items, item)
	}
	if unavailable > 0 && unavailable == len(items) {
		status := http.StatusBadGateway
		if store == nil {
			status = http.StatusServiceUnavailable
		}
		common.ApiErrorStatus(c, status, common.NewMessage("Cloud storage is unavailable. Try again later."))
		return
	}
	common.ApiSuccess(c, gin.H{"sessions": items})
}

// IntentChatSyncSessions signs uploads of gzip session objects. The client
// uploads each object with the returned request, then commits it with an
// upload naming its hashes. An object the cloud already holds needs no upload.
func IntentChatSyncSessions(c *gin.Context) {
	identity, ok := requireChatSync(c)
	if !ok {
		return
	}
	store := objectstore.SyncStore()
	if store == nil {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Cloud storage is not enabled on this site."), gin.H{"code": "OBJECT_STORAGE_DISABLED"})
		return
	}
	var request struct {
		Sessions []struct {
			SessionId    string `json:"session_id"`
			ObjectSha256 string `json:"object_sha256"`
			ObjectSize   int64  `json:"object_size"`
			OriginalSize int64  `json:"original_size"`
		} `json:"sessions"`
	}
	if !decodeChatSyncRequest(c, 64<<10, &request) {
		return
	}
	if len(request.Sessions) == 0 || len(request.Sessions) > chatSyncIntentSessions {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Upload between 1 and {{max}} sessions at a time", map[string]any{"max": chatSyncIntentSessions}))
		return
	}
	ids := make([]string, 0, len(request.Sessions))
	for _, session := range request.Sessions {
		if !chatSyncSessionIDPattern.MatchString(session.SessionId) || !chatSyncSHA256Pattern.MatchString(session.ObjectSha256) || session.ObjectSize <= 0 || session.OriginalSize < 0 {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid chat session"))
			return
		}
		ids = append(ids, session.SessionId)
	}
	existing, err := model.GetChatSyncSessionKeys(identity.UserID, ids)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	type intent struct {
		Generation string                     `json:"generation,omitempty"`
		SessionId  string                     `json:"session_id"`
		Status     string                     `json:"status"`
		Upload     *objectstore.SignedRequest `json:"upload,omitempty"`
	}
	intents := make([]intent, 0, len(request.Sessions))
	var charges []objectstore.ObjectCharge
	var uploads []model.ObjectUpload
	now := time.Now()
	for _, session := range request.Sessions {
		logical := objectstore.SyncSessionKey(identity.UserID, session.SessionId, session.ObjectSha256)
		generation, exists := objectstore.Generation(existing[session.SessionId], logical)
		switch {
		case session.ObjectSize > chatSyncObjectLimit || session.OriginalSize > operation_setting.ChatSyncMaxSessionBytes:
			intents = append(intents, intent{SessionId: session.SessionId, Status: chatSyncTooLarge})
		case exists:
			intents = append(intents, intent{SessionId: session.SessionId, Status: chatSyncIntentExists, Generation: generation})
		default:
			generation = common.GetUUID()
			key := objectstore.VersionedKey(logical, generation)
			upload, err := store.PresignPut(c.Request.Context(), key, session.ObjectSize, session.ObjectSha256, "application/octet-stream", "gzip")
			if err != nil {
				common.ApiError(c, err)
				return
			}
			intents = append(intents, intent{SessionId: session.SessionId, Status: chatSyncIntentUpload, Upload: &upload, Generation: generation})
			charges = append(charges, objectstore.ObjectCharge{Key: key, Size: session.ObjectSize})
			uploads = append(uploads, model.ObjectUpload{
				UserId: identity.UserID, Purpose: model.ObjectUploadSyncSession, ObjectKey: key,
				Size: session.ObjectSize, Sha256: session.ObjectSha256,
				// Room to upload and commit after the link expires.
				ExpiresAt: now.Add(store.TTL() + time.Hour).Unix(), CreatedAt: now.Unix(),
			})
		}
	}
	if len(charges) > 0 && !chargeObjectTransfer(c, identity.UserID, objectstore.Upload, charges, store) {
		return
	}
	if err := model.RecordObjectUploads(uploads); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"sessions": intents})
}

// UploadChatSyncSessions stores a batch of sessions the user chose to upload.
// Each session reports its own outcome; a session another device changed
// since this one last synced it comes back as a conflict unless forced.
func UploadChatSyncSessions(c *gin.Context) {
	identity, ok := requireChatSync(c)
	if !ok {
		return
	}
	var request struct {
		DeviceName string                `json:"device_name"`
		Sessions   []model.ChatSyncWrite `json:"sessions"`
	}
	if !decodeChatSyncRequest(c, chatSyncUploadLimit, &request) {
		return
	}
	if len(request.Sessions) == 0 || len(request.Sessions) > chatSyncBatchSessions {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Upload between 1 and {{max}} sessions at a time", map[string]any{"max": chatSyncBatchSessions}))
		return
	}
	deviceName := truncateChatSyncText(request.DeviceName, 64)
	limits := chatSyncLimits()
	now := common.GetTimestamp()
	store := objectstore.SyncStore()
	results := make([]model.ChatSyncResult, 0, len(request.Sessions))
	transferLimited := 0
	for _, write := range request.Sessions {
		direct := write.Content == "" && write.ObjectSha256 != ""
		valid := chatSyncSessionIDPattern.MatchString(write.SessionId) && write.MessageCount >= 0
		if direct {
			valid = valid && chatSyncSHA256Pattern.MatchString(write.ObjectSha256) && chatSyncSHA256Pattern.MatchString(write.ContentHash) && write.ObjectSize > 0 && write.OriginalSize >= 0
		} else {
			valid = valid && write.Content != ""
		}
		if !valid {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid chat session"))
			return
		}
		write.Name = truncateChatSyncText(write.Name, 200)
		if len(write.Content) > operation_setting.ChatSyncMaxSessionBytes || write.ObjectSize > chatSyncObjectLimit || write.OriginalSize > operation_setting.ChatSyncMaxSessionBytes {
			results = append(results, model.ChatSyncResult{SessionId: write.SessionId, Status: chatSyncTooLarge})
			continue
		}
		if direct && store == nil {
			common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Cloud storage is not enabled on this site."), gin.H{"code": "OBJECT_STORAGE_DISABLED"})
			return
		}

		var object *model.ChatSyncObject
		switch {
		case direct:
			var err error
			object, err = verifyChatSyncUpload(c.Request.Context(), store, identity.UserID, write)
			switch {
			case errors.Is(err, errObjectTransferLimit):
				// Keep the results of the other sessions in this batch.
				results = append(results, model.ChatSyncResult{SessionId: write.SessionId, Status: model.ChatSyncLimited})
				transferLimited++
				continue
			case errors.Is(err, objectstore.ErrTooLarge):
				results = append(results, model.ChatSyncResult{SessionId: write.SessionId, Status: chatSyncTooLarge})
				continue
			case errors.Is(err, model.ErrObjectUploadMissing), errors.Is(err, objectstore.ErrNotFound):
				results = append(results, model.ChatSyncResult{SessionId: write.SessionId, Status: chatSyncMissing})
				continue
			case err != nil:
				common.ApiErrorStatus(c, http.StatusBadGateway, common.NewMessage("Cloud storage is unavailable. Try again later."))
				return
			}
		case store != nil:
			// An older client sends the content; the server stores it in the
			// bucket on its behalf.
			stored, err := model.StoreChatSyncContent(c.Request.Context(), store, identity.UserID, write.SessionId, write.Content)
			if err != nil {
				common.ApiErrorStatus(c, http.StatusBadGateway, common.NewMessage("Cloud storage is unavailable. Try again later."))
				return
			}
			object = stored
		}
		result, err := model.SaveChatSyncSession(identity.UserID, write, object, deviceName, limits, now)
		if errors.Is(err, model.ErrObjectUploadMissing) {
			results = append(results, model.ChatSyncResult{SessionId: write.SessionId, Status: chatSyncMissing})
			continue
		}
		if err != nil {
			common.ApiError(c, err)
			return
		}
		results = append(results, result)
	}
	if transferLimited == len(results) {
		objectTransferLimitResponse(c)
		return
	}
	common.ApiSuccess(c, gin.H{"results": results})
}

// DeleteChatSyncSession removes one session from the cloud; the copies on the
// user's devices are not touched.
func DeleteChatSyncSession(c *gin.Context) {
	identity, ok := requireChatSync(c)
	if !ok {
		return
	}
	deleted, err := model.DeleteChatSyncSession(identity.UserID, c.Param("session_id"), common.GetTimestamp())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !deleted {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Chat session not found"))
		return
	}
	common.ApiSuccess(c, gin.H{"session_id": c.Param("session_id")})
}

// requireChatSync admits a login session (the client's own, or the browser's)
// while chat sync is enabled. Access tokens are refused by the route rules.
func requireChatSync(c *gin.Context) (service.AuthIdentity, bool) {
	identity, ok := requireBrowserSession(c)
	if !ok {
		return identity, false
	}
	if !operation_setting.GetChatSyncSetting().Enabled {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Chat sync is disabled on this site."), gin.H{"code": "CHAT_SYNC_DISABLED"})
		return identity, false
	}
	return identity, true
}

func chatSyncLimits() model.ChatSyncLimits {
	settings := operation_setting.GetChatSyncSetting()
	return model.ChatSyncLimits{
		MaxSessions: int64(settings.MaxSessionsPerUser),
		MaxBytes:    int64(settings.MaxMegabytesPerUser) << 20,
	}
}

// decodeChatSyncRequest reads a JSON body bounded by limit and by the site's
// request body limit.
func decodeChatSyncRequest(c *gin.Context, limit int64, target any) bool {
	if constant.MaxRequestBodyMB > 0 {
		limit = min(limit, int64(constant.MaxRequestBodyMB)<<20)
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	body, err := io.ReadAll(c.Request.Body)
	if err == nil {
		err = common.Unmarshal(body, target)
	}
	if err == nil {
		return true
	}
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		common.ApiErrorStatus(c, http.StatusRequestEntityTooLarge, common.NewMessage("The upload is too large. Upload fewer sessions at a time."))
		return false
	}
	common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid chat session"))
	return false
}

func truncateChatSyncText(value string, max int) string {
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > max {
		return string(runes[:max])
	}
	return value
}

var errObjectTransferLimit = errors.New("daily cloud transfer limit reached")

func objectTransferLimitResponse(c *gin.Context) {
	common.ApiErrorStatus(c, http.StatusTooManyRequests, common.NewMessage("Daily cloud transfer limit reached. Try again tomorrow."), gin.H{"code": "OBJECT_QUOTA_EXCEEDED"})
}

// chargeObjectTransfer counts signed objects against the user's daily
// allowance, answering 429 when they do not fit.
func chargeObjectTransfer(c *gin.Context, userID int, direction objectstore.Direction, charges []objectstore.ObjectCharge, store *objectstore.Store) bool {
	settings := operation_setting.GetObjectStorageSetting()
	limit := int64(settings.DailyDownloadMegabytesPerUser) << 20
	if direction == objectstore.Upload {
		limit = int64(settings.DailyUploadMegabytesPerUser) << 20
	}
	charged, err := objectstore.Charge(c.Request.Context(), userID, direction, charges, limit, store.TTL())
	if err != nil {
		common.ApiError(c, err)
		return false
	}
	if !charged {
		objectTransferLimitResponse(c)
		return false
	}
	return true
}

// The signed checksum binds each physical upload to immutable gzip bytes.
// Keep only server-measured metadata so retries need a HEAD, not another
// billable download. A cache miss always revalidates, including legacy rows.
type chatSyncDigest struct {
	size int64
	hash string
}

var chatSyncDigests = hot.NewHotCache[string, chatSyncDigest](hot.LRU, 4096).WithTTL(time.Hour).Build()

func verifyChatSyncUpload(ctx context.Context, store *objectstore.Store, userID int, write model.ChatSyncWrite) (*model.ChatSyncObject, error) {
	logical := objectstore.SyncSessionKey(userID, write.SessionId, write.ObjectSha256)
	stored, err := model.GetChatSyncStoredObject(userID, write.SessionId)
	if err != nil {
		return nil, err
	}
	object := &model.ChatSyncObject{Key: stored.ObjectKey, Size: write.ObjectSize}
	if _, ok := objectstore.Generation(object.Key, logical); !ok {
		pending, err := model.PendingObjectUpload(userID, model.ObjectUploadSyncSession, logical, write.ObjectSha256, write.ObjectSize, write.Generation)
		if err != nil {
			return nil, err
		}
		object.Key, object.UploadID = pending.ObjectKey, pending.Id
	}
	info, err := store.Head(ctx, object.Key)
	if err != nil {
		return nil, err
	}
	if info.Size != write.ObjectSize || (info.ChecksumSHA256 != "" && info.ChecksumSHA256 != write.ObjectSha256) {
		return nil, model.ErrObjectUploadMissing
	}
	// The committed object was verified when it was saved; a client that
	// re-sends it changes at most the name and needs no download.
	if object.UploadID == 0 && stored.ContentHash == write.ContentHash {
		return object, nil
	}

	// Concurrent commits share one verification. Its GET is separate from
	// the client's signed download, which may happen in the same TTL window.
	digest, _, err := chatSyncDigests.GetWithLoaders(object.Key, func(_ []string) (map[string]chatSyncDigest, error) {
		limit := int64(operation_setting.GetObjectStorageSetting().DailyDownloadMegabytesPerUser) << 20
		charges := []objectstore.ObjectCharge{{Key: "verify/" + object.Key, Size: info.Size}}
		charged, err := objectstore.Charge(ctx, userID, objectstore.Download, charges, limit, store.TTL())
		if err != nil {
			return nil, err
		}
		if !charged {
			return nil, errObjectTransferLimit
		}
		data, err := store.Get(ctx, object.Key, chatSyncObjectLimit)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != write.ObjectSize || hex.EncodeToString(sum[:]) != write.ObjectSha256 {
			return nil, model.ErrObjectUploadMissing
		}
		return map[string]chatSyncDigest{object.Key: measureChatSyncContent(data)}, nil
	})
	if err != nil {
		return nil, err
	}
	if digest.size > operation_setting.ChatSyncMaxSessionBytes {
		return nil, objectstore.ErrTooLarge
	}
	// Older direct clients omit original_size. The measured limit and
	// content hash apply to them as well, without a second upload.
	if digest.size == 0 || (write.OriginalSize != 0 && write.OriginalSize != digest.size) || digest.hash != write.ContentHash {
		return nil, model.ErrObjectUploadMissing
	}
	return object, nil
}

// Read through the gzip trailer to check its checksum. A zero digest means
// the upload was empty or malformed. Stop at the first byte over the limit.
func measureChatSyncContent(data []byte) chatSyncDigest {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return chatSyncDigest{}
	}
	defer reader.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(reader, operation_setting.ChatSyncMaxSessionBytes+1))
	if err != nil {
		return chatSyncDigest{}
	}
	return chatSyncDigest{size: size, hash: hex.EncodeToString(hash.Sum(nil))}
}

// readChatSyncObject reads a session's content from the bucket for a client
// that cannot download it itself.
func readChatSyncObject(ctx context.Context, store *objectstore.Store, key string) (string, error) {
	data, err := store.Get(ctx, key, chatSyncObjectLimit)
	if err != nil {
		return "", err
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(reader, chatSyncLegacyReadLimit+1))
	if err != nil {
		return "", err
	}
	if len(content) > chatSyncLegacyReadLimit {
		return "", objectstore.ErrTooLarge
	}
	return string(content), nil
}
