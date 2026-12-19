package model

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/samber/hot"
	"gorm.io/gorm"
)

// With object storage a conversation keeps its messages in the bucket, cut
// at message boundaries into segments of about PlaygroundSegmentTarget bytes
// of JSON. Content then holds the rest of the document and Segments the list
// of segment objects. A segment object is the gzip of a JSON array of
// messages, stored under the SHA-256 of that array, so an unchanged run of
// messages keeps its object from one save to the next.
const (
	PlaygroundSegmentTarget = 256 * 1024
	PlaygroundMaxSegments   = 512
	// PlaygroundSegmentFreshness is how long after its upload a new segment
	// object may be committed; the upload cleanup removes it after that.
	PlaygroundSegmentFreshness = time.Hour
	// PlaygroundSegmentOrphanAge is how old a segment object no conversation
	// lists must be before the bucket sweep removes it.
	PlaygroundSegmentOrphanAge = 24 * time.Hour
)

var (
	// ErrPlaygroundStorageDisabled tells the browser to retry as a whole document.
	ErrPlaygroundStorageDisabled = errors.New("Cloud storage is not enabled on this site.")
	// ErrPlaygroundStorageUnavailable reports that the bucket holding a
	// conversation cannot be reached or is no longer configured.
	ErrPlaygroundStorageUnavailable = errors.New("Cloud storage is unavailable. Try again later.")
	// ErrPlaygroundSegmentMissing reports a committed segment that is not in
	// the bucket as described; the client uploads it again or saves the
	// whole document instead.
	ErrPlaygroundSegmentMissing = errors.New("A part of this conversation did not reach cloud storage. Save again.")
	// ErrPlaygroundTransferLimit reports that a read from the bucket would
	// exceed the user's daily download allowance.
	ErrPlaygroundTransferLimit = errors.New("Daily cloud transfer limit reached. Try again tomorrow.")
)

// chargePlaygroundRead counts a download the server makes from the bucket on
// a user's behalf against that user's daily allowance. Reads sharing a key
// within the allowance window are charged once; an empty key charges this
// read on its own.
func chargePlaygroundRead(ctx context.Context, store *objectstore.Store, userId int, key string, size int64) error {
	if key == "" {
		key = "server-read/" + common.GetUUID()
	}
	limit := int64(operation_setting.GetObjectStorageSetting().DailyDownloadMegabytesPerUser) << 20
	charges := []objectstore.ObjectCharge{{Key: key, Size: size}}
	charged, err := objectstore.Charge(ctx, userId, objectstore.Download, charges, limit, store.TTL())
	if err != nil {
		common.SysLog(common.LogText("playground download allowance check failed: %v", err))
		return ErrPlaygroundStorageUnavailable
	}
	if !charged {
		return ErrPlaygroundTransferLimit
	}
	return nil
}

// PlaygroundSegment describes one segment object.
type PlaygroundSegment struct {
	// Hash is the SHA-256 of the uncompressed JSON array; it names the object.
	Hash string `json:"hash"`
	// Sha256 and Size describe the stored gzip bytes.
	Sha256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// Bytes is the length of the uncompressed JSON array.
	Bytes int64 `json:"bytes"`
	// Generation names this upload, or is empty for a legacy object.
	Generation string `json:"generation,omitempty"`
}

func validSha256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && value == strings.ToLower(value)
}

func (s PlaygroundSegment) valid() bool {
	return validSha256Hex(s.Hash) && validSha256Hex(s.Sha256) &&
		s.Size > 0 && s.Size <= PlaygroundDocumentLimit && s.Bytes > 2 && s.Bytes <= PlaygroundDocumentLimit
}

// ValidatePlaygroundSegment checks one segment a client describes.
func ValidatePlaygroundSegment(segment PlaygroundSegment) error {
	if !segment.valid() {
		return ErrPlaygroundInvalid
	}
	return nil
}

// validatePlaygroundSegments checks a segment list a client sends.
func validatePlaygroundSegments(segments []PlaygroundSegment) error {
	if len(segments) > PlaygroundMaxSegments {
		return ErrPlaygroundTooLarge
	}
	var total int64
	seen := make(map[string]bool, len(segments))
	for _, segment := range segments {
		if !segment.valid() || seen[segment.Hash] {
			return ErrPlaygroundInvalid
		}
		seen[segment.Hash] = true
		total += segment.Bytes
	}
	if total > PlaygroundDocumentLimit {
		return ErrPlaygroundTooLarge
	}
	return nil
}

// PlaygroundConversationPrefix holds every segment object of a conversation.
func PlaygroundConversationPrefix(userId int, conversationId int64) string {
	return objectstore.PlaygroundConversationPrefix(userId, strconv.FormatInt(conversationId, 10))
}

// PlaygroundSegmentKey is where a segment object of a conversation lives.
func PlaygroundSegmentKey(userId int, conversationId int64, hash string) string {
	return objectstore.PlaygroundSegmentKey(userId, strconv.FormatInt(conversationId, 10), hash)
}

func (s PlaygroundSegment) ObjectKey(userID int, id int64) string {
	return objectstore.VersionedKey(PlaygroundSegmentKey(userID, id, s.Hash), s.Generation)
}

func (row *PlaygroundConversation) segments() ([]PlaygroundSegment, error) {
	segments := []PlaygroundSegment{}
	if row.Segments == "" {
		return segments, nil
	}
	if err := common.UnmarshalJsonStr(string(row.Segments), &segments); err != nil {
		return nil, ErrPlaygroundDamaged
	}
	return segments, nil
}

// splitPlaygroundMessages cuts messages into JSON arrays of about
// PlaygroundSegmentTarget bytes; a larger message makes a segment of its own.
// The web client cuts the same way, so both name unchanged runs alike.
// On a replay, layout can supply a previous writer's segment boundaries.
func splitPlaygroundMessages(messages []json.RawMessage, layout []PlaygroundSegment) [][]byte {
	var parts [][]byte
	var current bytes.Buffer
	for _, message := range messages {
		target := PlaygroundSegmentTarget
		if len(parts) < len(layout) {
			target = int(layout[len(parts)].Bytes)
		}
		if current.Len() > 0 && current.Len()+1+len(message)+1 > target {
			current.WriteByte(']')
			parts = append(parts, bytes.Clone(current.Bytes()))
			current.Reset()
		}
		if current.Len() == 0 {
			current.WriteByte('[')
		} else {
			current.WriteByte(',')
		}
		current.Write(message)
	}
	if current.Len() > 0 {
		current.WriteByte(']')
		parts = append(parts, bytes.Clone(current.Bytes()))
	}
	return parts
}

// packPlaygroundSegment compresses one JSON array into a segment object.
func packPlaygroundSegment(raw []byte) (PlaygroundSegment, []byte, error) {
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(raw); err != nil {
		return PlaygroundSegment{}, nil, err
	}
	if err := writer.Close(); err != nil {
		return PlaygroundSegment{}, nil, err
	}
	hash := sha256.Sum256(raw)
	objectSum := sha256.Sum256(packed.Bytes())
	return PlaygroundSegment{
		Hash:   hex.EncodeToString(hash[:]),
		Sha256: hex.EncodeToString(objectSum[:]),
		Size:   int64(packed.Len()),
		Bytes:  int64(len(raw)),
	}, packed.Bytes(), nil
}

// splitPlaygroundDocument separates the messages of a document from the rest.
func splitPlaygroundDocument(document []byte) (map[string]json.RawMessage, []json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if err := common.Unmarshal(document, &fields); err != nil {
		return nil, nil, ErrPlaygroundInvalid
	}
	var messages []json.RawMessage
	if raw, ok := fields["messages"]; ok {
		if err := common.Unmarshal(raw, &messages); err != nil {
			return nil, nil, ErrPlaygroundInvalid
		}
	}
	delete(fields, "messages")
	return fields, messages, nil
}

// playgroundObjectContext bounds the bucket calls of one request.
func playgroundObjectContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Minute)
}

// playgroundObjectColumns stores document in the bucket: segments not in
// current are uploaded, and the columns describe the result. Every upload is
// recorded before it starts; the caller consumes the returned records in the
// transaction that writes the columns, and the cleanup removes the objects of
// a write that never got that far.
func playgroundObjectColumns(store *objectstore.Store, userId int, conversationId int64, document []byte, current []PlaygroundSegment) (map[string]any, []int, error) {
	fields, messages, err := splitPlaygroundDocument(document)
	if err != nil {
		return nil, nil, err
	}
	rest, err := common.Marshal(fields)
	if err != nil {
		return nil, nil, ErrPlaygroundInvalid
	}
	known := make(map[string]PlaygroundSegment, len(current))
	for _, segment := range current {
		known[segment.Hash] = segment
	}
	segments := []PlaygroundSegment{}
	var uploads []ObjectUpload
	var bodies [][]byte
	now := time.Now()
	for _, raw := range splitPlaygroundMessages(messages, nil) {
		hash := sha256.Sum256(raw)
		if segment, ok := known[hex.EncodeToString(hash[:])]; ok {
			segments = append(segments, segment)
			continue
		}
		segment, packed, err := packPlaygroundSegment(raw)
		if err != nil {
			return nil, nil, err
		}
		segment.Generation = common.GetUUID()
		uploads = append(uploads, ObjectUpload{
			UserId: userId, Purpose: ObjectUploadPlaygroundSegment, ObjectKey: segment.ObjectKey(userId, conversationId),
			Size: segment.Size, Sha256: segment.Sha256,
			ExpiresAt: now.Add(PlaygroundSegmentFreshness).Unix(), CreatedAt: now.Unix(),
		})
		bodies = append(bodies, packed)
		known[segment.Hash] = segment
		segments = append(segments, segment)
	}
	uploadIDs := make([]int, len(uploads))
	err = DB.Transaction(func(tx *gorm.DB) error {
		for i := range uploads {
			if err := tx.Create(&uploads[i]).Error; err != nil {
				return err
			}
			uploadIDs[i] = uploads[i].Id
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := playgroundObjectContext()
	defer cancel()
	for i, upload := range uploads {
		if err := store.Put(ctx, upload.ObjectKey, bodies[i], upload.Sha256, "application/json", "gzip"); err != nil {
			common.SysLog(common.LogText("playground segment upload failed: %v", err))
			return nil, nil, ErrPlaygroundStorageUnavailable
		}
	}
	columns, err := playgroundSegmentColumns(rest, segments, int64(len(document)))
	return columns, uploadIDs, err
}

func playgroundSegmentColumns(rest []byte, segments []PlaygroundSegment, documentBytes int64) (map[string]any, error) {
	list, err := common.Marshal(segments)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"content":          LongText(rest),
		"segments":         LongText(list),
		"storage":          StorageObject,
		"content_bytes":    documentBytes,
		"archived_at":      0,
		"archived_content": gorm.Expr("NULL"),
	}, nil
}

// A complete save after rollback moves the row back to the database.
// Missing configuration while writes are enabled is an outage, not a rollback.
func playgroundStoredColumns(row *PlaygroundConversation, document []byte) (map[string]any, []int, error) {
	settings := operation_setting.GetObjectStorageSetting()
	if !settings.Enabled || !settings.PlaygroundEnabled || row.Id == 0 {
		return playgroundPlainColumns(document), nil, nil
	}
	store := objectstore.PlaygroundStore()
	if store == nil {
		if row.Storage == StorageObject {
			return nil, nil, ErrPlaygroundStorageUnavailable
		}
		return playgroundPlainColumns(document), nil, nil
	}
	current, err := row.segments()
	if err != nil {
		return nil, nil, err
	}
	return playgroundObjectColumns(store, row.UserId, row.Id, document, current)
}

// Retire only the old manifest. The same conversation may have been
// migrated again by the time the queue runs.
func (row *PlaygroundConversation) retireSegmentsOnRollback(tx *gorm.DB, storage string) error {
	if row.Storage != StorageObject || storage != StorageDatabase {
		return nil
	}
	segments, err := row.segments()
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(segments))
	for _, segment := range segments {
		keys = append(keys, segment.ObjectKey(row.UserId, row.Id))
	}
	return QueueObjectDeletionsWithTx(tx, time.Now().Unix(), keys...)
}

// playgroundCommittedColumns stores a document whose messages the client
// uploaded as segments. A segment the conversation already lists is taken as
// it is; any other must be in the bucket, freshly uploaded, as described.
func playgroundCommittedColumns(row *PlaygroundConversation, document []byte, segments []PlaygroundSegment) (map[string]any, []int, error) {
	settings := operation_setting.GetObjectStorageSetting()
	if !settings.Enabled || !settings.PlaygroundEnabled || row.Storage != StorageObject {
		return nil, nil, ErrPlaygroundStorageDisabled
	}
	store := objectstore.PlaygroundStore()
	if store == nil {
		return nil, nil, ErrPlaygroundStorageUnavailable
	}
	fields, messages, err := splitPlaygroundDocument(document)
	if err != nil || len(messages) != 0 {
		return nil, nil, ErrPlaygroundInvalid
	}
	rest, err := common.Marshal(fields)
	if err != nil {
		return nil, nil, ErrPlaygroundInvalid
	}
	current, _ := row.segments()
	listed := make(map[string]PlaygroundSegment, len(current))
	for _, segment := range current {
		listed[segment.Hash] = segment
	}
	ctx, cancel := playgroundObjectContext()
	defer cancel()
	cutoff := time.Now().Add(-PlaygroundSegmentFreshness)
	total := int64(len(rest))
	var uploadIDs []int
	for i, segment := range segments {
		total += segment.Bytes
		if existing, ok := listed[segment.Hash]; ok {
			if existing.Sha256 != segment.Sha256 || existing.Size != segment.Size || existing.Bytes != segment.Bytes {
				return nil, nil, ErrPlaygroundSegmentMissing
			}
			segments[i] = existing
			continue
		}
		logical := PlaygroundSegmentKey(row.UserId, row.Id, segment.Hash)
		pending, err := PendingObjectUpload(row.UserId, ObjectUploadPlaygroundSegment, logical, segment.Sha256, segment.Size, segment.Generation)
		if errors.Is(err, ErrObjectUploadMissing) {
			return nil, nil, ErrPlaygroundSegmentMissing
		}
		if err != nil {
			return nil, nil, err
		}
		segments[i].Generation, _ = objectstore.Generation(pending.ObjectKey, logical)
		uploadIDs = append(uploadIDs, pending.Id)
		info, err := store.Head(ctx, pending.ObjectKey)
		if errors.Is(err, objectstore.ErrNotFound) {
			return nil, nil, ErrPlaygroundSegmentMissing
		}
		if err != nil {
			common.SysLog(common.LogText("playground segment check failed: %v", err))
			return nil, nil, ErrPlaygroundStorageUnavailable
		}
		if info.Size != segment.Size || (info.ChecksumSHA256 != "" && info.ChecksumSHA256 != segment.Sha256) || info.LastModified.Before(cutoff) {
			return nil, nil, ErrPlaygroundSegmentMissing
		}
		// The client names the hash and uncompressed size; read the object
		// to hold the segment to them and to the rules for messages. A
		// retried commit reads the same immutable object and is not charged
		// again.
		if err := chargePlaygroundRead(ctx, store, row.UserId, "verify/"+pending.ObjectKey, segment.Size); err != nil {
			return nil, nil, err
		}
		segmentMessages, err := readPlaygroundSegment(ctx, store, pending.ObjectKey, segment)
		if errors.Is(err, ErrPlaygroundDamaged) {
			return nil, nil, ErrPlaygroundSegmentMissing
		}
		if err != nil {
			common.SysLog(common.LogText("playground segment check failed: %v", err))
			return nil, nil, ErrPlaygroundStorageUnavailable
		}
		if err := validatePlaygroundMessages(segmentMessages, map[string]bool{}); err != nil {
			return nil, nil, err
		}
	}
	columns, err := playgroundSegmentColumns(rest, segments, total)
	return columns, uploadIDs, err
}

// readPlaygroundSegment downloads one segment and returns its messages,
// checking that they are the ones the segment names.
func readPlaygroundSegment(ctx context.Context, store *objectstore.Store, key string, segment PlaygroundSegment) ([]json.RawMessage, error) {
	packed, err := store.Get(ctx, key, PlaygroundDocumentLimit)
	if err != nil {
		return nil, err
	}
	raw := packed
	if len(packed) >= 2 && packed[0] == 0x1f && packed[1] == 0x8b {
		reader, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return nil, ErrPlaygroundDamaged
		}
		// Read no more than the segment says it holds, so a segment cannot
		// expand past the size counted against the document limit.
		raw, err = io.ReadAll(io.LimitReader(reader, min(segment.Bytes, PlaygroundDocumentLimit)+1))
		if err != nil {
			return nil, ErrPlaygroundDamaged
		}
	}
	if int64(len(raw)) != segment.Bytes {
		return nil, ErrPlaygroundDamaged
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != segment.Hash {
		return nil, ErrPlaygroundDamaged
	}
	var messages []json.RawMessage
	if err := common.Unmarshal(raw, &messages); err != nil {
		return nil, ErrPlaygroundDamaged
	}
	return messages, nil
}

// playgroundCachedDocument is the document of a conversation kept in the
// bucket at one revision, as this server last wrote or assembled it.
type playgroundCachedDocument struct {
	revision int64
	hash     string
	document json.RawMessage
}

// Assembling a document downloads all of its segments and is charged to the
// user, so every autosave would pay for the whole conversation again. One
// entry per conversation, at most 8 MB each, bounds the memory.
var playgroundDocuments = hot.NewHotCache[int64, playgroundCachedDocument](hot.LRU, 32).WithTTL(15 * time.Minute).Build()

// rememberPlaygroundDocument keeps the document of row at its current
// revision. Every write that changes the content advances the revision, so a
// later revision never matches an older entry.
func rememberPlaygroundDocument(row *PlaygroundConversation, document json.RawMessage) {
	if row.Storage != StorageObject || row.Revision <= 0 {
		playgroundDocuments.Delete(row.Id)
		return
	}
	playgroundDocuments.Set(row.Id, playgroundCachedDocument{revision: row.Revision, hash: row.LastHash, document: document})
}

// ForgetPlaygroundDocuments drops every kept document, as a restart does.
func ForgetPlaygroundDocuments() {
	playgroundDocuments.Purge()
}

// objectDocument assembles the document of a conversation kept in the
// bucket. The segments download a few at a time.
func (row *PlaygroundConversation) objectDocument() (json.RawMessage, error) {
	if cached, ok, _ := playgroundDocuments.Get(row.Id); ok && cached.revision == row.Revision && cached.hash == row.LastHash {
		return cached.document, nil
	}
	store := objectstore.ReadStore()
	if store == nil {
		return nil, ErrPlaygroundStorageUnavailable
	}
	segments, err := row.segments()
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if err := common.UnmarshalJsonStr(string(row.Content), &fields); err != nil {
		return nil, ErrPlaygroundDamaged
	}
	ctx, cancel := playgroundObjectContext()
	defer cancel()
	var size int64
	for _, segment := range segments {
		size += segment.Size
	}
	if err := chargePlaygroundRead(ctx, store, row.UserId, "", size); err != nil {
		return nil, err
	}
	// Browsers that save by segments never need this read; the log shows how
	// much bucket traffic the server-side fallback causes.
	common.SysLog(common.LogText("playground conversation %d read whole from the bucket: %d bytes", row.Id, size))
	parts := make([][]json.RawMessage, len(segments))
	errs := make([]error, len(segments))
	limit := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, segment := range segments {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			parts[i], errs[i] = readPlaygroundSegment(ctx, store, segment.ObjectKey(row.UserId, row.Id), segment)
		})
	}
	wg.Wait()
	messages := []json.RawMessage{}
	for i, part := range parts {
		if errs[i] != nil {
			if errors.Is(errs[i], ErrPlaygroundDamaged) {
				return nil, errs[i]
			}
			common.SysLog(common.LogText("playground segment download failed: %v", errs[i]))
			return nil, ErrPlaygroundStorageUnavailable
		}
		messages = append(messages, part...)
	}
	list, err := common.MarshalRawText(messages)
	if err != nil {
		return nil, err
	}
	fields["messages"] = list
	document, err := common.MarshalRawText(fields)
	if err != nil {
		return nil, err
	}
	rememberPlaygroundDocument(row, document)
	return document, nil
}

// manifestDocument is the document of a conversation kept in the bucket with
// its messages left empty, for a client that downloads the segments itself.
func (row *PlaygroundConversation) manifestDocument() (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if err := common.UnmarshalJsonStr(string(row.Content), &fields); err != nil {
		return nil, ErrPlaygroundDamaged
	}
	fields["messages"] = json.RawMessage("[]")
	return common.Marshal(fields)
}

// GetPlaygroundSegments returns the segments of a conversation kept in the
// bucket, or nil for one kept in the database.
func GetPlaygroundSegments(userId int, id int64) ([]PlaygroundSegment, error) {
	var row PlaygroundConversation
	if err := playgroundDB().Select("id", "user_id", "storage", "segments").Where("user_id = ? AND id = ?", userId, id).First(&row).Error; err != nil {
		return nil, err
	}
	if row.Storage != StorageObject {
		return nil, nil
	}
	return row.segments()
}

// MovePlaygroundConversationToObjects stores the document of a conversation
// kept in the database in the bucket instead. Revision and times stay: the
// content is unchanged. A concurrent write wins; the segments of a move that
// failed or lost go with their expired upload records.
func MovePlaygroundConversationToObjects(store *objectstore.Store, id int64) (bool, error) {
	var row PlaygroundConversation
	err := playgroundDB().Where("id = ? AND storage = ?", id, StorageDatabase).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	document, err := row.document()
	if err != nil {
		return false, err
	}
	columns, uploadIDs, err := playgroundObjectColumns(store, row.UserId, row.Id, document, nil)
	if err != nil {
		return false, err
	}
	moved := false
	err = playgroundDB().Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&PlaygroundConversation{}).
			Where("id = ? AND revision = ? AND storage = ? AND archived_at = ?", row.Id, row.Revision, StorageDatabase, row.ArchivedAt).
			Updates(columns)
		if result.Error != nil || result.RowsAffected != 1 {
			return result.Error
		}
		moved = true
		return consumeObjectUploads(tx, uploadIDs)
	})
	return moved && err == nil, err
}

// PlaygroundConversationsInDatabase lists up to limit conversations, after
// afterId, still kept in the database.
func PlaygroundConversationsInDatabase(afterId int64, limit int) ([]int64, error) {
	var ids []int64
	err := playgroundDB().Model(&PlaygroundConversation{}).
		Where("id > ? AND storage = ?", afterId, StorageDatabase).
		Order("id").Limit(limit).Pluck("id", &ids).Error
	return ids, err
}

// PlaygroundObjectConversation is what the bucket sweep needs of a
// conversation kept in the bucket.
type PlaygroundObjectConversation struct {
	Id     int64
	UserId int
}

// RecentObjectPlaygroundConversations lists, after afterId, conversations
// kept in the bucket and written since the given time in milliseconds; only
// a write leaves segments behind.
func RecentObjectPlaygroundConversations(sinceMillis int64, afterId int64, limit int) ([]PlaygroundObjectConversation, error) {
	rows := []PlaygroundObjectConversation{}
	err := playgroundDB().Model(&PlaygroundConversation{}).Select("id", "user_id").
		Where("id > ? AND storage = ? AND update_time >= ?", afterId, StorageObject, sinceMillis).
		Order("id").Limit(limit).Scan(&rows).Error
	return rows, err
}

// PlaygroundSegmentKeys returns the physical object keys a conversation lists now, or
// none when it is gone.
func PlaygroundSegmentKeys(id int64) (map[string]bool, error) {
	var row PlaygroundConversation
	err := playgroundDB().Select("id", "user_id", "segments").Where("id = ? AND storage = ?", id, StorageObject).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	segments, err := row.segments()
	if err != nil {
		return nil, err
	}
	keys := make(map[string]bool, len(segments))
	for _, segment := range segments {
		keys[segment.ObjectKey(row.UserId, id)] = true
	}
	return keys, nil
}

// playgroundColumnBytes is the document size the columns record.
func playgroundColumnBytes(columns map[string]any) int64 {
	switch value := columns["content_bytes"].(type) {
	case int64:
		return value
	case int:
		return int64(value)
	}
	return 0
}
