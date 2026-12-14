package controller

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// playgroundError answers a failed playground request with the status the
// error calls for; its default is neutral because reads use it too.
func playgroundError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := common.NewMessage("Playground request failed")
	var maxBytes *http.MaxBytesError
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		status, message = http.StatusNotFound, common.NewMessage("Conversation not found")
	case errors.Is(err, model.ErrPlaygroundConflict):
		status, message = http.StatusConflict, common.NewMessage(err.Error())
	case errors.Is(err, model.ErrPlaygroundLimit):
		status, message = http.StatusForbidden, common.NewMessage(err.Error())
	case errors.Is(err, model.ErrPlaygroundInvalid), errors.Is(err, model.ErrPlaygroundSettingsInvalid):
		status, message = http.StatusBadRequest, common.NewMessage(err.Error())
	case errors.As(err, &maxBytes), errors.Is(err, model.ErrPlaygroundTooLarge):
		status, message = http.StatusRequestEntityTooLarge, common.NewMessage(model.ErrPlaygroundTooLarge.Error())
	case errors.Is(err, model.ErrPlaygroundStorageDisabled):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage(err.Error()), gin.H{"code": "OBJECT_STORAGE_DISABLED"})
		return
	case errors.Is(err, model.ErrPlaygroundSegmentMissing):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage(err.Error()), gin.H{"code": "SEGMENT_MISSING"})
		return
	case errors.Is(err, model.ErrPlaygroundStorageUnavailable):
		status, message = http.StatusServiceUnavailable, common.NewMessage(err.Error())
	}
	common.ApiErrorStatus(c, status, message)
}

// decodePlaygroundRequest reads a JSON body bounded by the document limit.
func decodePlaygroundRequest(c *gin.Context, target any) bool {
	limit := int64(model.PlaygroundDocumentLimit)
	if constant.MaxRequestBodyMB > 0 {
		limit = min(limit, int64(constant.MaxRequestBodyMB)*1024*1024)
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	body, err := io.ReadAll(c.Request.Body)
	if err == nil {
		err = common.Unmarshal(body, target)
	}
	if err != nil {
		var maxBytes *http.MaxBytesError
		if !errors.As(err, &maxBytes) {
			err = model.ErrPlaygroundInvalid
		}
		playgroundError(c, err)
		return false
	}
	return true
}

func ListPlaygroundConversations(c *gin.Context) {
	page := common.GetPageQuery(c)
	rows, count, err := model.ListPlaygroundConversations(c.GetInt("id"), c.Query("keyword"), page)
	if err != nil {
		playgroundError(c, err)
		return
	}
	page.SetItems(rows)
	page.SetTotal(int(count))
	common.ApiSuccess(c, page)
}

// GetPlaygroundConversation opens a conversation. A client that asks for
// segments downloads the messages of a conversation kept in the bucket
// itself; any other gets the whole document, which the server reads from the
// bucket and counts against the user's daily download allowance.
func GetPlaygroundConversation(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	userId := c.GetInt("id")
	direct := c.Query("segments") == "1"
	if !direct {
		segments, err := model.GetPlaygroundSegments(userId, id)
		if err != nil {
			playgroundError(c, err)
			return
		}
		if len(segments) > 0 && !chargePlaygroundSegments(c, userId, id, segments) {
			return
		}
	}
	row, err := model.GetPlaygroundConversation(userId, id, direct)
	if err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, row)
}

// respondPlaygroundSaved answers a write. The client already holds the document
// it sent, so with return=meta only the saved metadata goes back instead of a
// second copy of a document of up to several megabytes. Clients that do not
// ask still receive the full row.
func respondPlaygroundSaved(c *gin.Context, row *model.PlaygroundConversationDetail) {
	if c.Query("return") == "meta" {
		common.ApiSuccess(c, row.PlaygroundConversation)
		return
	}
	common.ApiSuccess(c, row)
}

func CreatePlaygroundConversation(c *gin.Context) {
	var write model.PlaygroundWrite
	if !decodePlaygroundRequest(c, &write) {
		return
	}
	row, err := model.CreatePlaygroundConversation(c.GetInt("id"), write)
	if err != nil {
		playgroundError(c, err)
		return
	}
	respondPlaygroundSaved(c, row)
}

func SavePlaygroundConversation(c *gin.Context) {
	var write model.PlaygroundWrite
	if !decodePlaygroundRequest(c, &write) {
		return
	}
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	row, err := model.SavePlaygroundConversation(c.GetInt("id"), id, write)
	if err != nil {
		playgroundError(c, err)
		return
	}
	respondPlaygroundSaved(c, row)
}

func PatchPlaygroundConversation(c *gin.Context) {
	var patch model.PlaygroundPatch
	if !decodePlaygroundRequest(c, &patch) {
		return
	}
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	row, err := model.PatchPlaygroundConversation(c.GetInt("id"), id, patch)
	if err != nil {
		playgroundError(c, err)
		return
	}
	respondPlaygroundSaved(c, row)
}

func DeletePlaygroundConversation(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	if err := model.DeletePlaygroundConversation(c.GetInt("id"), id); err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func ImportPlaygroundConversation(c *gin.Context) {
	var request struct {
		Source model.PlaygroundLegacySource `json:"source"`
	}
	if !decodePlaygroundRequest(c, &request) {
		return
	}
	result, err := model.ImportPlaygroundConversation(c.GetInt("id"), request.Source)
	if err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

func PlaygroundUploadStatus(c *gin.Context) {
	size, _ := strconv.Atoi(c.Query("size"))
	result, err := model.GetPlaygroundUpload(c.GetInt("id"), c.Param("fingerprint"), size)
	if err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}
func PlaygroundUploadChunk(c *gin.Context) {
	var request struct {
		Size    int    `json:"size"`
		Index   int    `json:"index"`
		Hash    string `json:"hash"`
		Content string `json:"content"`
	}
	if !decodePlaygroundRequest(c, &request) {
		return
	}
	err := model.SavePlaygroundUploadChunk(c.GetInt("id"), c.Param("fingerprint"), request.Size, request.Index, request.Hash, request.Content)
	if err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}
func PlaygroundUploadComplete(c *gin.Context) {
	var request struct {
		Size int `json:"size"`
	}
	if !decodePlaygroundRequest(c, &request) {
		return
	}
	result, err := model.CompletePlaygroundUpload(c.GetInt("id"), c.Param("fingerprint"), request.Size)
	if err != nil {
		playgroundError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

const playgroundSegmentBatch = 64

// chargePlaygroundSegments counts segments against the user's daily download
// allowance, answering the request when they do not fit.
func chargePlaygroundSegments(c *gin.Context, userId int, id int64, segments []model.PlaygroundSegment) bool {
	store := objectstore.ReadStore()
	if store == nil {
		playgroundError(c, model.ErrPlaygroundStorageUnavailable)
		return false
	}
	charges := make([]objectstore.ObjectCharge, 0, len(segments))
	for _, segment := range segments {
		charges = append(charges, objectstore.ObjectCharge{Key: segment.ObjectKey(userId, id), Size: segment.Size})
	}
	return chargeObjectTransfer(c, userId, objectstore.Download, charges, store)
}

// SignPlaygroundSegments signs downloads of segments a conversation lists.
func SignPlaygroundSegments(c *gin.Context) {
	var request struct {
		Hashes []string `json:"hashes"`
	}
	if !decodePlaygroundRequest(c, &request) {
		return
	}
	if len(request.Hashes) == 0 || len(request.Hashes) > model.PlaygroundMaxSegments {
		playgroundError(c, model.ErrPlaygroundInvalid)
		return
	}
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	userId := c.GetInt("id")
	segments, err := model.GetPlaygroundSegments(userId, id)
	if err != nil {
		playgroundError(c, err)
		return
	}
	listed := make(map[string]model.PlaygroundSegment, len(segments))
	for _, segment := range segments {
		listed[segment.Hash] = segment
	}
	wanted := make([]model.PlaygroundSegment, 0, len(request.Hashes))
	for _, hash := range request.Hashes {
		segment, ok := listed[hash]
		if !ok {
			// The conversation changed since the client read its list.
			playgroundError(c, model.ErrPlaygroundConflict)
			return
		}
		wanted = append(wanted, segment)
	}
	if !chargePlaygroundSegments(c, userId, id, wanted) {
		return
	}
	store := objectstore.ReadStore()
	if store == nil {
		playgroundError(c, model.ErrPlaygroundStorageUnavailable)
		return
	}
	downloads := make(map[string]objectstore.SignedRequest, len(wanted))
	for _, segment := range wanted {
		download, err := store.PresignGet(c.Request.Context(), segment.ObjectKey(userId, id))
		if err != nil {
			playgroundError(c, model.ErrPlaygroundStorageUnavailable)
			return
		}
		downloads[segment.Hash] = download
	}
	common.ApiSuccess(c, gin.H{"downloads": downloads})
}

// IntentPlaygroundSegments signs uploads of the segments a client is about to
// commit. A segment the conversation already lists needs no upload; the
// answer gives it as listed, for the client to commit unchanged.
func IntentPlaygroundSegments(c *gin.Context) {
	var request struct {
		Segments []model.PlaygroundSegment `json:"segments"`
	}
	if !decodePlaygroundRequest(c, &request) {
		return
	}
	if len(request.Segments) == 0 || len(request.Segments) > playgroundSegmentBatch {
		playgroundError(c, model.ErrPlaygroundInvalid)
		return
	}
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	userId := c.GetInt("id")
	segments, err := model.GetPlaygroundSegments(userId, id)
	if err != nil {
		playgroundError(c, err)
		return
	}
	store := objectstore.PlaygroundStore()
	if segments == nil || store == nil {
		// Only a conversation kept in the bucket takes uploaded segments.
		playgroundError(c, model.ErrPlaygroundStorageDisabled)
		return
	}
	listed := make(map[string]model.PlaygroundSegment, len(segments))
	for _, segment := range segments {
		listed[segment.Hash] = segment
	}
	type intent struct {
		Hash    string                     `json:"hash"`
		Status  string                     `json:"status"`
		Segment *model.PlaygroundSegment   `json:"segment,omitempty"`
		Upload  *objectstore.SignedRequest `json:"upload,omitempty"`
	}
	intents := make([]intent, 0, len(request.Segments))
	var charges []objectstore.ObjectCharge
	var uploads []model.ObjectUpload
	now := time.Now()
	for _, segment := range request.Segments {
		if existing, ok := listed[segment.Hash]; ok {
			intents = append(intents, intent{Hash: segment.Hash, Status: "exists", Segment: &existing})
			continue
		}
		if err := model.ValidatePlaygroundSegment(segment); err != nil {
			playgroundError(c, err)
			return
		}
		segment.Generation = common.GetUUID()
		key := segment.ObjectKey(userId, id)
		upload, err := store.PresignPut(c.Request.Context(), key, segment.Size, segment.Sha256, "application/json", "gzip")
		if err != nil {
			playgroundError(c, model.ErrPlaygroundStorageUnavailable)
			return
		}
		intents = append(intents, intent{Hash: segment.Hash, Status: "upload", Segment: &segment, Upload: &upload})
		charges = append(charges, objectstore.ObjectCharge{Key: key, Size: segment.Size})
		uploads = append(uploads, model.ObjectUpload{
			UserId: userId, Purpose: model.ObjectUploadPlaygroundSegment, ObjectKey: key,
			Size: segment.Size, Sha256: segment.Sha256,
			ExpiresAt: now.Add(store.TTL() + model.PlaygroundSegmentFreshness).Unix(), CreatedAt: now.Unix(),
		})
	}
	if len(charges) > 0 && !chargeObjectTransfer(c, userId, objectstore.Upload, charges, store) {
		return
	}
	if err := model.RecordObjectUploads(uploads); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"segments": intents})
}
