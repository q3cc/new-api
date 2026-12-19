package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const PlaygroundDocumentLimit = 8 * 1024 * 1024

// Caps on what one user may keep; variables so tests can lower them.
var (
	PlaygroundMaxConversationsPerUser = 500
	PlaygroundMaxUploadsPerUser       = 5
)

// playgroundPacketHeadroom leaves room in a MySQL packet for the rest of the
// statement around a document at the size limit.
const playgroundPacketHeadroom = 1024 * 1024

// playgroundPacketWarning says whether a MySQL max_allowed_packet value is too
// small to store the largest playground conversation, and how to report it.
func playgroundPacketWarning(packet int64) (string, bool) {
	needed := int64(PlaygroundDocumentLimit + playgroundPacketHeadroom)
	if packet <= 0 || packet >= needed {
		return "", false
	}
	return common.LogText("MySQL max_allowed_packet is %d bytes, below the %d bytes a playground conversation may need; raise it in the MySQL server configuration", packet, needed), true
}

// warnMySQLPacketLimit logs once at startup when the server would reject the
// largest conversation the playground accepts. The setting is not changed.
func warnMySQLPacketLimit(db *gorm.DB) {
	var packet int64
	if err := db.Raw("SELECT @@max_allowed_packet").Scan(&packet).Error; err != nil {
		return
	}
	if text, warn := playgroundPacketWarning(packet); warn {
		common.SysLog(text)
	}
}

var (
	ErrPlaygroundInvalid  = errors.New("Invalid conversation data")
	ErrPlaygroundConflict = errors.New("This conversation has changed. Load the latest version or save a copy.")
	ErrPlaygroundTooLarge = errors.New("Conversation exceeds the size limit")
	ErrPlaygroundLimit    = errors.New("Playground limit reached")
)

// Deleted conversations retain only their identifiers, so delayed creation or
// import retries cannot resurrect messages the owner has removed.
type PlaygroundConversation struct {
	Id            int64          `json:"id"`
	UserId        int            `json:"-" gorm:"not null;uniqueIndex:uk_playground_create,priority:1;index:idx_playground_owner_time,priority:1"`
	CreationId    string         `json:"-" gorm:"size:64;not null;uniqueIndex:uk_playground_create,priority:2"`
	CreationHash  string         `json:"-" gorm:"size:64;not null"`
	Title         string         `json:"title" gorm:"size:200;not null"`
	Revision      int64          `json:"revision" gorm:"not null"`
	Content       LongText       `json:"-" gorm:"not null"`
	LastOperation string         `json:"-" gorm:"size:64;not null"`
	LastHash      string         `json:"-" gorm:"size:64;not null"`
	CreateTime    int64          `json:"create_time" gorm:"not null"`
	UpdateTime    int64          `json:"update_time" gorm:"not null;index:idx_playground_owner_time,priority:2;index:idx_playground_archive,priority:2"`
	DeletedAt     gorm.DeletedAt `json:"-" gorm:"index"`
	// OpenTime is when the conversation was last opened; 0 until then.
	OpenTime int64 `json:"-" gorm:"not null;default:0"`
	// ContentBytes is the size of the uncompressed document, which an
	// archived conversation no longer shows in Content.
	ContentBytes int64 `json:"content_bytes" gorm:"not null;default:0"`
	// ArchivedAt is when the document moved into ArchivedContent, compressed;
	// 0 while it is stored in Content.
	ArchivedAt      int64    `json:"archived_at" gorm:"not null;default:0;index:idx_playground_archive,priority:1"`
	ArchivedContent LongBlob `json:"-"`
	// Storage is "s3" once the messages live in the bucket as Segments; Content
	// then holds the rest of the document. A full save can move it back to DB.
	Storage  string   `json:"storage" gorm:"type:varchar(16);not null;default:'db'"`
	Segments LongText `json:"-"`
}

type PlaygroundImport struct {
	Id             int64
	UserId         int    `gorm:"not null;uniqueIndex:uk_playground_import,priority:1"`
	Fingerprint    string `gorm:"size:64;not null;uniqueIndex:uk_playground_import,priority:2"`
	ConversationId int64  `gorm:"not null"`
}

type PlaygroundDocument struct {
	Messages            []json.RawMessage              `json:"messages"`
	Config              map[string]any                 `json:"config"`
	ParameterEnabled    map[string]bool                `json:"parameterEnabled"`
	Draft               string                         `json:"draft"`
	CompressionSettings *PlaygroundCompressionSettings `json:"compressionSettings,omitempty"`
	ContextLimits       map[string]int                 `json:"contextLimits,omitempty"`
	Compression         *PlaygroundCompression         `json:"compression,omitempty"`
	CompressionAttempt  string                         `json:"compressionAttempt,omitempty"`
}

type PlaygroundConversationDetail struct {
	PlaygroundConversation
	Document json.RawMessage `json:"document"`
	// Segments, when present, hold the messages of a document whose own
	// messages are empty; the client downloads them from the bucket.
	Segments []PlaygroundSegment `json:"segments,omitempty"`
}

type PlaygroundWrite struct {
	OperationId string          `json:"operation_id"`
	Revision    int64           `json:"revision"`
	Title       string          `json:"title"`
	Document    json.RawMessage `json:"document"`
	// Segments, when present, replace the messages of Document, which must be
	// empty: the client has uploaded them to the bucket itself.
	Segments []PlaygroundSegment `json:"segments,omitempty"`
}

// SQL trace output must never include a user's conversation document.
func playgroundDB() *gorm.DB {
	return DB.Session(&gorm.Session{Logger: logger.Discard})
}

func (write *PlaygroundWrite) Validate() error {
	write.Title = strings.TrimSpace(write.Title)
	if len(write.Document) > PlaygroundDocumentLimit {
		return ErrPlaygroundTooLarge
	}
	if len(write.OperationId) < 16 || len(write.OperationId) > 64 || utf8.RuneCountInString(write.Title) > 200 || write.Revision < 0 {
		return ErrPlaygroundInvalid
	}
	var doc PlaygroundDocument
	if common.Unmarshal(write.Document, &doc) != nil || doc.Messages == nil || doc.Config == nil || doc.ParameterEnabled == nil {
		return ErrPlaygroundInvalid
	}
	segmented := write.Segments != nil
	if segmented {
		if len(doc.Messages) != 0 {
			return ErrPlaygroundInvalid
		}
		if err := validatePlaygroundSegments(write.Segments); err != nil {
			return err
		}
	}
	for key, value := range doc.Config {
		switch key {
		case "model", "group":
			if _, ok := value.(string); !ok {
				return ErrPlaygroundInvalid
			}
		case "stream":
			if _, ok := value.(bool); !ok {
				return ErrPlaygroundInvalid
			}
		case "temperature", "top_p", "max_tokens", "frequency_penalty", "presence_penalty", "seed":
			if value == nil && key == "seed" {
				continue
			}
			if _, ok := value.(float64); !ok {
				return ErrPlaygroundInvalid
			}
		default:
			return ErrPlaygroundInvalid
		}
	}
	for key := range doc.ParameterEnabled {
		switch key {
		case "temperature", "top_p", "max_tokens", "frequency_penalty", "presence_penalty", "seed":
		default:
			return ErrPlaygroundInvalid
		}
	}
	keys := make(map[string]bool, len(doc.Messages))
	if err := validatePlaygroundMessages(doc.Messages, keys); err != nil {
		return err
	}
	if doc.CompressionSettings != nil {
		if err := doc.CompressionSettings.Validate(); err != nil {
			return err
		}
	}
	if doc.CompressionAttempt != "" && doc.CompressionAttempt != "requested" && doc.CompressionAttempt != "failed" {
		return ErrPlaygroundSettingsInvalid
	}
	for name, limit := range doc.ContextLimits {
		capability := GetPlaygroundModelCapability(name)
		// Models outside the capability table get their limit from the user or
		// from a provider's context-length error, within a plausible bound.
		ceiling := maxPlaygroundCustomContextLimit
		if capability.TextGeneration {
			ceiling = max(capability.ContextWindow, capability.InputLimit)
		}
		if !validPlaygroundModelName(name) || limit < 1 || limit > ceiling {
			return ErrPlaygroundSettingsInvalid
		}
	}
	if c := doc.Compression; c != nil {
		// Any chat model may have produced the summary: without a configured
		// compression model the conversation's own model compresses.
		if strings.TrimSpace(c.Summary) == "" || (!segmented && !keys[c.Boundary]) || len(c.SourceHash) != 64 || !validPlaygroundModelName(c.Model) || c.CreatedAt <= 0 {
			return ErrPlaygroundSettingsInvalid
		}
	}
	return nil
}

// validatePlaygroundMessages checks stored conversation messages and adds
// their keys to keys; a key already there is a duplicate. Whole documents and
// the segments a browser uploads are held to the same rules.
func validatePlaygroundMessages(messages []json.RawMessage, keys map[string]bool) error {
	for _, raw := range messages {
		var message struct {
			SelectedVersionId string `json:"selectedVersionId"`
			Key               string `json:"key"`
			From              string `json:"from"`
			Status            string `json:"status"`
			Versions          []struct {
				Id      string `json:"id"`
				Content string `json:"content"`
			} `json:"versions"`
		}
		if common.Unmarshal(raw, &message) != nil || message.Key == "" || keys[message.Key] || len(message.Versions) == 0 {
			return ErrPlaygroundInvalid
		}
		keys[message.Key] = true
		switch message.From {
		case "user", "assistant", "system":
		default:
			return ErrPlaygroundInvalid
		}
		switch message.Status {
		case "", "loading", "streaming", "complete", "error", "interrupted":
		default:
			return ErrPlaygroundInvalid
		}
		selectedFound := message.SelectedVersionId == ""
		for _, version := range message.Versions {
			if version.Id == "" {
				return ErrPlaygroundInvalid
			}
			selectedFound = selectedFound || version.Id == message.SelectedVersionId
		}
		if !selectedFound {
			return ErrPlaygroundInvalid
		}
	}
	return nil
}

func playgroundWriteHash(write PlaygroundWrite) string {
	data := append(append([]byte(write.Title), 0), write.Document...)
	if write.Segments != nil {
		list, _ := common.Marshal(write.Segments)
		data = append(append(data, 0), list...)
	}
	value := sha256.Sum256(data)
	return hex.EncodeToString(value[:])
}

// playgroundSaveHash identifies an edit by title, non-message fields and
// ordered uncompressed message hashes. A whole-document fallback uses the
// same boundaries as the browser. Compression and upload generations can
// change across attempts. Creation receipts keep their original byte hashes.
func playgroundSaveHash(write PlaygroundWrite, layout []PlaygroundSegment) (string, error) {
	fields, messages, err := splitPlaygroundDocument(write.Document)
	if err != nil {
		return "", err
	}
	hashes := make([]string, 0, len(write.Segments))
	if write.Segments != nil {
		for _, segment := range write.Segments {
			hashes = append(hashes, segment.Hash)
		}
	} else {
		for _, raw := range splitPlaygroundMessages(messages, layout) {
			sum := sha256.Sum256(raw)
			hashes = append(hashes, hex.EncodeToString(sum[:]))
		}
	}
	data, err := common.Marshal(struct {
		Title    string
		Fields   map[string]json.RawMessage
		Messages []string
	}{write.Title, fields, hashes})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// GetPlaygroundConversation opens a conversation: it records the opening and
// stores an archived document uncompressed again. With segments a
// conversation kept in the bucket comes as its segment list, for the client
// to download, instead of as a whole document.
func GetPlaygroundConversation(userId int, id int64, segments bool) (*PlaygroundConversationDetail, error) {
	var row PlaygroundConversation
	if err := playgroundDB().Where("user_id = ? AND id = ?", userId, id).First(&row).Error; err != nil {
		return nil, err
	}
	if segments && row.Storage == StorageObject {
		list, err := row.segments()
		if err != nil {
			return nil, err
		}
		document, err := row.manifestDocument()
		if err != nil {
			return nil, err
		}
		touchPlaygroundConversation(&row, time.Now().UnixMilli())
		return &PlaygroundConversationDetail{PlaygroundConversation: row, Document: document, Segments: list}, nil
	}
	document, err := row.document()
	if err != nil {
		common.SysLog(common.LogText("archived playground conversation %d cannot be decompressed", row.Id))
		return nil, err
	}
	now := time.Now().UnixMilli()
	if row.ArchivedAt != 0 {
		restorePlaygroundConversation(&row, document, now)
	} else {
		touchPlaygroundConversation(&row, now)
	}
	return &PlaygroundConversationDetail{PlaygroundConversation: row, Document: document}, nil
}

func ListPlaygroundConversations(userId int, keyword string, page *common.PageInfo) ([]PlaygroundConversation, int64, error) {
	rows := make([]PlaygroundConversation, 0)
	var count int64
	query := playgroundDB().Model(&PlaygroundConversation{}).Where("user_id = ?", userId)
	keyword = strings.TrimSpace(keyword)
	if utf8.RuneCountInString(keyword) > 200 {
		return nil, 0, ErrPlaygroundInvalid
	}
	if keyword != "" {
		query = query.Where("title LIKE ? ESCAPE '!'", containsSearchPattern(keyword))
	}
	if err := query.Count(&count).Error; err != nil {
		return nil, 0, err
	}
	// Out-of-range paging falls back to the first page of a bounded size.
	size := max(1, min(page.GetPageSize(), 100))
	err := query.Select("id", "title", "revision", "create_time", "update_time", "content_bytes", "archived_at", "storage").Order("update_time DESC, id DESC").Offset(max(page.GetPage()-1, 0) * size).Limit(size).Find(&rows).Error
	return rows, count, err
}

// requirePlaygroundConversationRoom refuses a new conversation once the user
// keeps the maximum; deleted conversations do not count.
func requirePlaygroundConversationRoom(tx *gorm.DB, userId int) error {
	var count int64
	if err := tx.Model(&PlaygroundConversation{}).Where("user_id = ?", userId).Count(&count).Error; err != nil {
		return err
	}
	if count >= int64(PlaygroundMaxConversationsPerUser) {
		return ErrPlaygroundLimit
	}
	return nil
}

func CreatePlaygroundConversation(userId int, write PlaygroundWrite) (*PlaygroundConversationDetail, error) {
	if write.Segments != nil {
		return nil, ErrPlaygroundInvalid
	}
	if err := write.Validate(); err != nil {
		return nil, err
	}
	hash := playgroundWriteHash(write)
	now := time.Now().UnixMilli()
	row := PlaygroundConversation{UserId: userId, CreationId: write.OperationId, CreationHash: hash, Title: write.Title, Revision: 1, Content: LongText(write.Document), ContentBytes: int64(len(write.Document)), LastOperation: write.OperationId, LastHash: hash, CreateTime: now, UpdateTime: now}
	err := playgroundDB().Transaction(func(tx *gorm.DB) error {
		// A replay of a known creation must succeed even when the user is at
		// the limit, so the room check only guards an actual insert.
		var existing int64
		if err := tx.Model(&PlaygroundConversation{}).Unscoped().Where("user_id = ? AND creation_id = ?", userId, write.OperationId).Count(&existing).Error; err != nil {
			return err
		}
		if existing == 0 {
			if err := requirePlaygroundConversationRoom(tx, userId); err != nil {
				return err
			}
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
	})
	if err != nil {
		return nil, err
	}
	if err := playgroundDB().Unscoped().Where("user_id = ? AND creation_id = ?", userId, write.OperationId).First(&row).Error; err != nil {
		return nil, err
	}
	if row.DeletedAt.Valid {
		return nil, gorm.ErrRecordNotFound
	}
	if row.CreationHash != hash || row.Revision != 1 {
		return nil, ErrPlaygroundConflict
	}
	if row.Storage == StorageDatabase {
		moveNewPlaygroundConversation(&row)
	}
	// The bucket now holds what was just sent, unless another write landed
	// since.
	if row.Revision == 1 && row.LastHash == hash {
		rememberPlaygroundDocument(&row, write.Document)
	}
	// A replay may find the conversation archived since it was created.
	document, err := row.document()
	if err != nil {
		return nil, err
	}
	return &PlaygroundConversationDetail{PlaygroundConversation: row, Document: document}, nil
}

// moveNewPlaygroundConversation stores a conversation just created in the
// bucket when playground storage is on. If the bucket fails, the
// conversation stays in the database for the migration to move later.
func moveNewPlaygroundConversation(row *PlaygroundConversation) {
	store := objectstore.PlaygroundStore()
	if store == nil {
		return
	}
	moved, err := MovePlaygroundConversationToObjects(store, row.Id)
	if err != nil {
		common.SysLog(common.LogText("playground conversation %d stays in the database: %v", row.Id, err))
		return
	}
	if moved {
		_ = playgroundDB().Where("id = ?", row.Id).First(row).Error
	}
}

// playgroundSavedRow answers a write without reading the document back: the
// caller already holds the document it sent, so only the metadata is read.
func playgroundSavedRow(userId int, id int64, document json.RawMessage) (*PlaygroundConversationDetail, error) {
	var row PlaygroundConversation
	if err := playgroundDB().Select("id", "user_id", "title", "revision", "last_operation", "last_hash", "create_time", "update_time", "content_bytes", "archived_at", "storage").
		Where("user_id = ? AND id = ?", userId, id).First(&row).Error; err != nil {
		return nil, err
	}
	return &PlaygroundConversationDetail{PlaygroundConversation: row, Document: document}, nil
}

func SavePlaygroundConversation(userId int, id int64, write PlaygroundWrite) (*PlaygroundConversationDetail, error) {
	if err := write.Validate(); err != nil {
		return nil, err
	}
	hash, err := playgroundSaveHash(write, nil)
	if err != nil {
		return nil, err
	}
	var current PlaygroundConversation
	if err := playgroundDB().Select("id", "user_id", "revision", "last_operation", "storage", "segments").Where("user_id = ? AND id = ?", userId, id).First(&current).Error; err != nil {
		return nil, err
	}
	if current.Revision != write.Revision || current.LastOperation == write.OperationId {
		return playgroundUnchangedSave(userId, id, write, hash)
	}
	var columns map[string]any
	var uploadIDs []int
	if write.Segments != nil {
		columns, uploadIDs, err = playgroundCommittedColumns(&current, write.Document, write.Segments)
	} else {
		columns, uploadIDs, err = playgroundStoredColumns(&current, write.Document)
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	columns["title"], columns["revision"], columns["last_operation"], columns["last_hash"], columns["update_time"] = write.Title, write.Revision+1, write.OperationId, hash, now
	updated, err := current.commit(columns, uploadIDs)
	if err != nil {
		return nil, err
	}
	if updated {
		// The update itself is the answer; a writer that lands right after it
		// must not turn this success into a conflict.
		var row PlaygroundConversation
		if err := playgroundDB().Select("id", "user_id", "create_time").Where("user_id = ? AND id = ?", userId, id).First(&row).Error; err != nil {
			return nil, err
		}
		row.Title, row.Revision, row.LastOperation, row.LastHash, row.UpdateTime = write.Title, write.Revision+1, write.OperationId, hash, now
		row.ContentBytes, row.Storage = playgroundColumnBytes(columns), columns["storage"].(string)
		// A save by segments sends the messages in the segments, not in
		// the document.
		if write.Segments == nil {
			rememberPlaygroundDocument(&row, write.Document)
		}
		return &PlaygroundConversationDetail{PlaygroundConversation: row, Document: write.Document}, nil
	}
	return playgroundUnchangedSave(userId, id, write, hash)
}

// commit writes columns if row is still at the revision it was read at, and
// with them consumes the uploads they reference and retires the segments they
// replace. It reports false when another write came first.
func (row *PlaygroundConversation) commit(columns map[string]any, uploadIDs []int) (bool, error) {
	updated := false
	update := func(tx *gorm.DB) error {
		result := tx.Model(&PlaygroundConversation{}).Where("id = ? AND revision = ?", row.Id, row.Revision).Updates(columns)
		if result.Error != nil || result.RowsAffected != 1 {
			return result.Error
		}
		updated = true
		if err := row.retireSegmentsOnRollback(tx, columns["storage"].(string)); err != nil {
			return err
		}
		return consumeObjectUploads(tx, uploadIDs)
	}
	// Only multi-table writes need an outer transaction. Ordinary saves
	// keep the single-statement compare-and-swap commit boundary.
	var err error
	if len(uploadIDs) > 0 || (row.Storage == StorageObject && columns["storage"] == StorageDatabase) {
		err = playgroundDB().Transaction(update)
	} else {
		err = update(playgroundDB())
	}
	if errors.Is(err, ErrObjectUploadMissing) {
		return false, ErrPlaygroundSegmentMissing
	}
	return updated && err == nil, err
}

// playgroundUnchangedSave answers a save that changed nothing: the same
// operation was applied before, the revision is stale, or the conversation
// is gone.
func playgroundUnchangedSave(userId int, id int64, write PlaygroundWrite, hash string) (*PlaygroundConversationDetail, error) {
	row, err := playgroundSavedRow(userId, id, write.Document)
	if err != nil {
		return nil, err
	}
	if row.LastOperation != write.OperationId || row.Revision != write.Revision+1 || row.Title != write.Title {
		return nil, ErrPlaygroundConflict
	}
	if row.LastHash == hash || row.LastHash == playgroundWriteHash(write) {
		return row, nil
	}

	// Older writers may have chosen different boundaries. Only on a retry
	// of the same operation, compare against the stored logical document.
	var stored PlaygroundConversation
	if err := playgroundDB().Where("id = ? AND user_id = ?", id, userId).First(&stored).Error; err != nil {
		return nil, err
	}
	if stored.Revision != row.Revision {
		return nil, ErrPlaygroundConflict
	}
	actual := PlaygroundWrite{Title: stored.Title}
	if stored.Storage == StorageObject && write.Segments == nil {
		// Compare the submitted messages at the stored boundaries locally.
		// No download is needed when a direct PUT falls back to a whole one.
		actual.Segments, err = stored.segments()
		if err != nil {
			return nil, err
		}
		actual.Document, err = stored.manifestDocument()
		if err != nil {
			return nil, err
		}
		hash, err = playgroundSaveHash(write, actual.Segments)
	} else {
		actual.Document, err = stored.document()
	}
	if err != nil {
		return nil, err
	}
	previous, err := playgroundSaveHash(actual, write.Segments)
	if err != nil {
		return nil, err
	}
	if previous != hash && write.Segments == nil {
		// A whole-document retry of an older PATCH can reproduce the
		// escaped message bytes locally, even for a stored S3 manifest.
		write.Document, err = common.Marshal(write.Document)
		if err != nil {
			return nil, ErrPlaygroundInvalid
		}
		hash, err = playgroundSaveHash(write, actual.Segments)
		if err != nil {
			return nil, err
		}
	}
	if previous != hash {
		return nil, ErrPlaygroundConflict
	}
	return row, nil
}

// PlaygroundPatch changes a conversation's title, some document fields, or
// the tail of its messages, so a save uploads only what changed instead of the
// whole document.
type PlaygroundPatch struct {
	OperationId string                     `json:"operation_id"`
	Revision    int64                      `json:"revision"`
	Title       *string                    `json:"title"`
	Patch       map[string]json.RawMessage `json:"patch"`
	Messages    *PlaygroundMessagesPatch   `json:"messages"`
}

// PlaygroundMessagesPatch keeps the first Keep stored messages and replaces
// everything after them with Append. The revision check guarantees the stored
// prefix is the one the client last saw.
type PlaygroundMessagesPatch struct {
	Keep   int               `json:"keep"`
	Append []json.RawMessage `json:"append"`
}

var playgroundPatchableKeys = []string{"config", "parameterEnabled", "draft", "compressionSettings", "contextLimits", "compression", "compressionAttempt", "titleGeneration"}

func PatchPlaygroundConversation(userId int, id int64, patch PlaygroundPatch) (*PlaygroundConversationDetail, error) {
	if len(patch.Patch) == 0 && patch.Title == nil && patch.Messages == nil {
		return nil, ErrPlaygroundInvalid
	}
	if patch.Messages != nil && (patch.Messages.Keep < 0 || patch.Messages.Append == nil) {
		return nil, ErrPlaygroundInvalid
	}
	for key := range patch.Patch {
		if !slices.Contains(playgroundPatchableKeys, key) {
			return nil, ErrPlaygroundInvalid
		}
	}
	saved, err := applyPlaygroundPatch(userId, id, patch)
	if errors.Is(err, ErrPlaygroundConflict) {
		// Another attempt of this operation may have landed meanwhile; a
		// second look then answers it as a replay.
		return applyPlaygroundPatch(userId, id, patch)
	}
	return saved, err
}

// applyPlaygroundPatch merges a patch into the conversation as read and
// commits it at that revision. No row is locked during the bucket calls.
func applyPlaygroundPatch(userId int, id int64, patch PlaygroundPatch) (*PlaygroundConversationDetail, error) {
	var current PlaygroundConversation
	if err := playgroundDB().Where("user_id = ? AND id = ?", userId, id).First(&current).Error; err != nil {
		return nil, err
	}
	replay := current.LastOperation == patch.OperationId
	if (replay && current.Revision != patch.Revision+1) || (!replay && current.Revision != patch.Revision) {
		return nil, ErrPlaygroundConflict
	}
	document, err := current.document()
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if err := common.Unmarshal(document, &fields); err != nil {
		return nil, ErrPlaygroundInvalid
	}
	// Older PATCH writers escaped HTML in messages. Compare both sides
	// with that encoder only on replay, keeping the stored segment bytes
	// and the hashes used for new saves unchanged.
	var before []byte
	if replay {
		before, err = common.Marshal(fields)
		if err != nil {
			return nil, ErrPlaygroundInvalid
		}
	}
	for key, value := range patch.Patch {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			delete(fields, key)
		} else {
			fields[key] = value
		}
	}
	if patch.Messages != nil {
		var messages []json.RawMessage
		if err := common.Unmarshal(fields["messages"], &messages); err != nil || patch.Messages.Keep > len(messages) {
			return nil, ErrPlaygroundInvalid
		}
		combined, err := common.MarshalRawText(append(messages[:patch.Messages.Keep:patch.Messages.Keep], patch.Messages.Append...))
		if err != nil {
			return nil, ErrPlaygroundInvalid
		}
		fields["messages"] = combined
	}
	merged, err := common.MarshalRawText(fields)
	if err != nil {
		return nil, ErrPlaygroundInvalid
	}
	write := PlaygroundWrite{OperationId: patch.OperationId, Revision: patch.Revision, Title: current.Title, Document: merged}
	if patch.Title != nil {
		write.Title = *patch.Title
	}
	if err := write.Validate(); err != nil {
		return nil, err
	}
	if replay {
		after, err := common.Marshal(fields)
		if err != nil {
			return nil, ErrPlaygroundInvalid
		}
		if write.Title != current.Title || !bytes.Equal(before, after) {
			return nil, ErrPlaygroundConflict
		}
		return &PlaygroundConversationDetail{PlaygroundConversation: current, Document: document}, nil
	}
	hash, err := playgroundSaveHash(write, nil)
	if err != nil {
		return nil, err
	}
	columns, uploadIDs, err := playgroundStoredColumns(&current, merged)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	columns["title"], columns["revision"], columns["last_operation"], columns["last_hash"], columns["update_time"] = write.Title, current.Revision+1, write.OperationId, hash, now
	updated, err := current.commit(columns, uploadIDs)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, ErrPlaygroundConflict
	}
	current.Title, current.Content, current.Revision, current.LastOperation, current.LastHash, current.UpdateTime = write.Title, LongText(merged), current.Revision+1, write.OperationId, hash, now
	current.ContentBytes, current.ArchivedAt, current.ArchivedContent, current.Storage = int64(len(merged)), 0, nil, columns["storage"].(string)
	rememberPlaygroundDocument(&current, merged)
	return &PlaygroundConversationDetail{PlaygroundConversation: current, Document: merged}, nil
}

// DeletePlaygroundConversation keeps only the identifiers of a conversation
// and queues the removal of its segments from the bucket.
func DeletePlaygroundConversation(userId int, id int64) error {
	columns := playgroundPlainColumns([]byte("{}"))
	columns["title"], columns["last_hash"], columns["deleted_at"], columns["revision"] = "", "", time.Now(), gorm.Expr("revision + 1")
	return playgroundDB().Transaction(func(tx *gorm.DB) error {
		var row PlaygroundConversation
		if err := lockForUpdate(tx).Select("id", "storage").Where("user_id = ? AND id = ?", userId, id).First(&row).Error; err != nil {
			return err
		}
		if err := tx.Model(&PlaygroundConversation{}).Where("id = ?", row.Id).Updates(columns).Error; err != nil {
			return err
		}
		// A conversation moved back to the database after a rollback may
		// still have earlier segments in the bucket.
		if row.Storage != StorageObject && objectstore.ReadStore() == nil {
			return nil
		}
		return QueueObjectDeletionsWithTx(tx, time.Now().Unix(), PlaygroundConversationPrefix(userId, id))
	})
}

// Raw legacy strings are hashed before normalization. The import receipt stays
// after deletion, and a failed transaction leaves neither receipt nor content.
type PlaygroundLegacySource struct {
	Messages         *string `json:"messages"`
	Config           *string `json:"config"`
	ParameterEnabled *string `json:"parameter_enabled"`
}

type PlaygroundImportResult struct {
	ConversationId int64 `json:"conversation_id"`
	Deleted        bool  `json:"deleted"`
}

func ImportPlaygroundConversation(userId int, source PlaygroundLegacySource) (*PlaygroundImportResult, error) {
	if source.Messages == nil && source.Config == nil && source.ParameterEnabled == nil {
		return nil, ErrPlaygroundInvalid
	}
	raw, err := common.Marshal(source)
	if err != nil {
		return nil, ErrPlaygroundInvalid
	}
	if len(raw) > PlaygroundDocumentLimit {
		return nil, ErrPlaygroundTooLarge
	}
	digest := sha256.Sum256(raw)
	fingerprint := hex.EncodeToString(digest[:])
	doc := PlaygroundDocument{Messages: []json.RawMessage{}, Config: map[string]any{}, ParameterEnabled: map[string]bool{}}
	for _, part := range []struct {
		raw    *string
		target any
	}{{source.Messages, &doc.Messages}, {source.Config, &doc.Config}, {source.ParameterEnabled, &doc.ParameterEnabled}} {
		if part.raw == nil {
			continue
		}
		value := []byte(*part.raw)
		var envelope struct {
			Version *int            `json:"version"`
			Data    json.RawMessage `json:"data"`
		}
		if common.Unmarshal(value, &envelope) == nil && envelope.Version != nil {
			if *envelope.Version != 1 {
				return nil, ErrPlaygroundInvalid
			}
			value = envelope.Data
		}
		if common.Unmarshal(value, part.target) != nil {
			return nil, ErrPlaygroundInvalid
		}
	}
	content, err := common.Marshal(doc)
	if err != nil {
		return nil, ErrPlaygroundInvalid
	}
	write := PlaygroundWrite{OperationId: fingerprint, Title: "Imported conversation", Document: content}
	if err := write.Validate(); err != nil {
		return nil, err
	}
	var result PlaygroundImportResult
	err = playgroundDB().Transaction(func(tx *gorm.DB) error {
		receipt := PlaygroundImport{UserId: userId, Fingerprint: fingerprint}
		insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&receipt)
		if insert.Error != nil {
			return insert.Error
		}
		if err := tx.Where("user_id = ? AND fingerprint = ?", userId, fingerprint).First(&receipt).Error; err != nil {
			return err
		}
		if receipt.ConversationId == 0 {
			if err := requirePlaygroundConversationRoom(tx, userId); err != nil {
				return err
			}
			now := time.Now().UnixMilli()
			hash := playgroundWriteHash(write)
			row := PlaygroundConversation{UserId: userId, CreationId: "import:" + fingerprint[:56], CreationHash: hash, Title: write.Title, Revision: 1, Content: LongText(content), ContentBytes: int64(len(content)), LastOperation: fingerprint, LastHash: hash, CreateTime: now, UpdateTime: now}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			receipt.ConversationId = row.Id
			if err := tx.Model(&receipt).Update("conversation_id", row.Id).Error; err != nil {
				return err
			}
		}
		var row PlaygroundConversation
		if err := tx.Unscoped().Select("id", "deleted_at").Where("user_id = ? AND id = ?", userId, receipt.ConversationId).First(&row).Error; err != nil {
			return err
		}
		result = PlaygroundImportResult{ConversationId: row.Id, Deleted: row.DeletedAt.Valid}
		return nil
	})
	if err == nil && !result.Deleted {
		moveNewPlaygroundConversation(&PlaygroundConversation{Id: result.ConversationId})
	}
	return &result, err
}
