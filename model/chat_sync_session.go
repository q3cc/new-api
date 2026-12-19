package model

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/objectstore"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// ChatSyncSession is one chat session a native client (Lyra Box) stored in the
// cloud. Content is the client's own serialization and is opaque here; the
// server only hashes it so clients can tell which sessions changed. Clients
// pull every session; they upload only when the user asks them to.
//
// With Storage "s3" the content is a gzip object at ObjectKey in the bucket
// and Content is empty. ContentHash stays the SHA-256 of the uncompressed
// content either way, which is what clients compare; Size is then the stored
// object's size.
type ChatSyncSession struct {
	Id              int      `json:"-"`
	UserId          int      `json:"-" gorm:"not null;uniqueIndex:uk_chat_sync_user_session,priority:1;index:idx_chat_sync_user_updated,priority:1"`
	SessionId       string   `json:"session_id" gorm:"type:varchar(64);not null;uniqueIndex:uk_chat_sync_user_session,priority:2"`
	Name            string   `json:"name" gorm:"type:varchar(255);not null;default:''"`
	Content         LongText `json:"-" gorm:"not null"`
	ContentHash     string   `json:"content_hash" gorm:"type:char(64);not null"`
	Size            int64    `json:"size" gorm:"type:bigint;not null"`
	MessageCount    int      `json:"message_count" gorm:"not null;default:0"`
	ClientUpdatedAt int64    `json:"client_updated_at" gorm:"type:bigint;not null;default:0"`
	DeviceName      string   `json:"device_name" gorm:"type:varchar(128);not null;default:''"`
	CreatedAt       int64    `json:"created_at" gorm:"type:bigint;not null;autoCreateTime:false"`
	UpdatedAt       int64    `json:"updated_at" gorm:"type:bigint;not null;autoUpdateTime:false;index:idx_chat_sync_user_updated,priority:2"`
	Storage         string   `json:"storage" gorm:"type:varchar(16);not null;default:'db'"`
	ObjectKey       string   `json:"-" gorm:"type:varchar(255);not null;default:''"`
}

// ChatSyncWrite is one session in an upload.
type ChatSyncWrite struct {
	SessionId       string `json:"session_id"`
	Name            string `json:"name"`
	Content         string `json:"content"`
	MessageCount    int    `json:"message_count"`
	ClientUpdatedAt int64  `json:"client_updated_at"`
	// BaseHash is the content hash the client last pulled or uploaded, or ""
	// for a session it has never synced. An upload over a session that changed
	// since then is refused unless Force is set.
	BaseHash string `json:"base_hash"`
	Force    bool   `json:"force"`
	// A client that uploaded the content to the bucket itself sends no
	// Content: ContentHash is the SHA-256 of the uncompressed content, and
	// ObjectSha256 and ObjectSize describe the gzip object it uploaded.
	ContentHash  string `json:"content_hash"`
	ObjectSha256 string `json:"object_sha256"`
	ObjectSize   int64  `json:"object_size"`
	Generation   string `json:"generation,omitempty"`
	// OriginalSize is the UTF-8 length before compression. Older clients omit it.
	OriginalSize int64 `json:"original_size,omitempty"`
}

// ChatSyncObject is where SaveChatSyncSession records content the bucket
// holds; the caller has checked that the object exists.
type ChatSyncObject struct {
	Key      string
	Size     int64
	UploadID int
}

// ChatSyncLimits bound what one user may store.
type ChatSyncLimits struct {
	MaxSessions int64
	MaxBytes    int64
}

// Upload outcomes, reported per session.
const (
	ChatSyncSaved     = "saved"
	ChatSyncUnchanged = "unchanged"
	ChatSyncConflict  = "conflict"
	ChatSyncLimited   = "limit_reached"
)

// ChatSyncResult is the outcome of one session in an upload. ContentHash and
// UpdatedAt describe the copy now in the cloud; on a conflict that is the
// other device's copy.
type ChatSyncResult struct {
	SessionId   string `json:"session_id"`
	Status      string `json:"status"`
	ContentHash string `json:"content_hash,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

// chatSyncDB keeps chat content out of SQL trace logs.
func chatSyncDB() *gorm.DB {
	return DB.Session(&gorm.Session{Logger: logger.Discard})
}

func chatSyncContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// ListChatSyncSessions returns a user's sessions without their content, most
// recently uploaded first.
func ListChatSyncSessions(userID int) ([]ChatSyncSession, error) {
	sessions := []ChatSyncSession{}
	err := chatSyncDB().Omit("content").Where("user_id = ?", userID).
		Order("updated_at desc").Order("id desc").
		Find(&sessions).Error
	return sessions, err
}

// GetChatSyncSessionKeys returns the object key of each named session the
// bucket holds.
func GetChatSyncSessionKeys(userID int, sessionIDs []string) (map[string]string, error) {
	var sessions []ChatSyncSession
	err := chatSyncDB().Select("session_id", "object_key").
		Where("user_id = ? AND session_id IN ? AND storage = ?", userID, sessionIDs, StorageObject).
		Find(&sessions).Error
	keys := make(map[string]string, len(sessions))
	for _, session := range sessions {
		keys[session.SessionId] = session.ObjectKey
	}
	return keys, err
}

// GetChatSyncStoredObject returns the object key and content hash of a
// session the bucket holds, or a zero session when it holds none.
func GetChatSyncStoredObject(userID int, sessionID string) (ChatSyncSession, error) {
	var session ChatSyncSession
	err := chatSyncDB().Select("object_key", "content_hash").
		Where("user_id = ? AND session_id = ? AND storage = ?", userID, sessionID, StorageObject).
		Limit(1).Find(&session).Error
	return session, err
}

// ChatSyncUsage returns how many sessions and content bytes a user stores.
func ChatSyncUsage(userID int) (sessions int64, bytes int64, err error) {
	return ChatSyncUsageWithTx(chatSyncDB(), userID)
}

// GetChatSyncSessions returns the named sessions of a user with content.
// Unknown ids are skipped.
func GetChatSyncSessions(userID int, sessionIDs []string) ([]ChatSyncSession, error) {
	sessions := []ChatSyncSession{}
	if len(sessionIDs) == 0 {
		return sessions, nil
	}
	err := chatSyncDB().Where("user_id = ? AND session_id IN ?", userID, sessionIDs).Find(&sessions).Error
	return sessions, err
}

// SaveChatSyncSession stores one uploaded session. It refuses to overwrite a
// session another device changed since this one last synced it, and keeps the
// user within limits; neither refusal is an error.
//
// With object set, the content is that object, named by write.ContentHash
// unless the server stored write.Content there itself; otherwise
// write.Content is stored in the database.
func SaveChatSyncSession(userID int, write ChatSyncWrite, object *ChatSyncObject, deviceName string, limits ChatSyncLimits, now int64) (ChatSyncResult, error) {
	result := ChatSyncResult{SessionId: write.SessionId}
	hash := chatSyncContentHash(write.Content)
	size := int64(len(write.Content))
	storage, objectKey, content := StorageDatabase, "", write.Content
	if object != nil {
		if write.Content == "" {
			hash = write.ContentHash
		}
		size = object.Size
		storage, objectKey, content = StorageObject, object.Key, ""
	}
	err := chatSyncDB().Transaction(func(tx *gorm.DB) error {
		var existing ChatSyncSession
		err := lockForUpdate(tx).Omit("content").Where("user_id = ? AND session_id = ?", userID, write.SessionId).First(&existing).Error
		found := err == nil
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if found && existing.ContentHash == hash && existing.Name == write.Name {
			result.Status, result.ContentHash, result.UpdatedAt = ChatSyncUnchanged, hash, existing.UpdatedAt
			return nil
		}
		if found && !write.Force && write.BaseHash != existing.ContentHash {
			result.Status, result.ContentHash, result.UpdatedAt = ChatSyncConflict, existing.ContentHash, existing.UpdatedAt
			return nil
		}

		if object != nil && object.UploadID == 0 && (!found || existing.ObjectKey != object.Key) {
			return ErrObjectUploadMissing
		}
		count, bytes, err := ChatSyncUsageWithTx(tx, userID)
		if err != nil {
			return err
		}
		if found {
			count--
			bytes -= existing.Size
		}
		if count+1 > limits.MaxSessions || bytes+size > limits.MaxBytes {
			result.Status = ChatSyncLimited
			return nil
		}

		if object != nil && object.UploadID != 0 {
			if err := consumeObjectUploads(tx, []int{object.UploadID}); err != nil {
				return err
			}
		}
		values := map[string]any{
			"name": write.Name, "content": LongText(content), "content_hash": hash, "size": size,
			"message_count": write.MessageCount, "client_updated_at": write.ClientUpdatedAt,
			"device_name": deviceName, "updated_at": now, "storage": storage, "object_key": objectKey,
		}
		if found {
			err = tx.Model(&ChatSyncSession{}).Where("id = ?", existing.Id).Updates(values).Error
			if err == nil && existing.ObjectKey != "" && existing.ObjectKey != objectKey {
				err = QueueObjectDeletionsWithTx(tx, now, existing.ObjectKey)
			}
		} else {
			err = tx.Create(&ChatSyncSession{
				UserId: userID, SessionId: write.SessionId, Name: write.Name, Content: LongText(content),
				ContentHash: hash, Size: size, MessageCount: write.MessageCount, ClientUpdatedAt: write.ClientUpdatedAt,
				DeviceName: deviceName, CreatedAt: now, UpdatedAt: now, Storage: storage, ObjectKey: objectKey,
			}).Error
		}
		if err != nil {
			return err
		}
		result.Status, result.ContentHash, result.UpdatedAt = ChatSyncSaved, hash, now
		return nil
	})
	return result, err
}

// ChatSyncUsageWithTx is ChatSyncUsage inside a transaction.
func ChatSyncUsageWithTx(tx *gorm.DB, userID int) (sessions int64, bytes int64, err error) {
	var usage struct {
		Sessions int64
		Bytes    int64
	}
	err = tx.Model(&ChatSyncSession{}).Where("user_id = ?", userID).
		Select("COUNT(*) AS sessions, COALESCE(SUM(size), 0) AS bytes").Scan(&usage).Error
	return usage.Sessions, usage.Bytes, err
}

// DeleteChatSyncSession removes one of a user's sessions from the cloud,
// queueing its object for removal from the bucket.
func DeleteChatSyncSession(userID int, sessionID string, now int64) (bool, error) {
	deleted := false
	err := chatSyncDB().Transaction(func(tx *gorm.DB) error {
		var existing ChatSyncSession
		err := lockForUpdate(tx).Omit("content").Where("user_id = ? AND session_id = ?", userID, sessionID).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.Where("id = ?", existing.Id).Delete(&ChatSyncSession{}).Error; err != nil {
			return err
		}
		deleted = true
		return QueueObjectDeletionsWithTx(tx, now, existing.ObjectKey)
	})
	return deleted, err
}

// StoreChatSyncContent writes content to the bucket as the gzip object a
// newer client would have uploaded. The object is recorded as an upload, so
// the cleanup removes it if no session ends up referencing it.
func StoreChatSyncContent(ctx context.Context, store *objectstore.Store, userID int, sessionID, content string) (*ChatSyncObject, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(content)); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	data := compressed.Bytes()
	sum := sha256.Sum256(data)
	objectSha := hex.EncodeToString(sum[:])
	key := objectstore.VersionedKey(objectstore.SyncSessionKey(userID, sessionID, objectSha), common.GetUUID())
	now := time.Now()
	upload := ObjectUpload{
		UserId: userID, Purpose: ObjectUploadSyncSession, ObjectKey: key, Size: int64(len(data)), Sha256: objectSha,
		ExpiresAt: now.Add(time.Hour).Unix(), CreatedAt: now.Unix(),
	}
	if err := DB.Create(&upload).Error; err != nil {
		return nil, err
	}
	if err := store.Put(ctx, key, data, objectSha, "application/octet-stream", "gzip"); err != nil {
		return nil, err
	}
	return &ChatSyncObject{Key: key, Size: int64(len(data)), UploadID: upload.Id}, nil
}

// ChatSyncSessionsInDatabase lists up to limit sessions, after afterID,
// whose content is still in the database.
func ChatSyncSessionsInDatabase(afterID int, limit int) ([]int, error) {
	var ids []int
	err := chatSyncDB().Model(&ChatSyncSession{}).Where("id > ? AND storage = ?", afterID, StorageDatabase).
		Order("id").Limit(limit).Pluck("id", &ids).Error
	return ids, err
}

// MoveChatSyncSessionToObject stores the content of a session kept in the
// database in the bucket instead. A concurrent upload wins.
func MoveChatSyncSessionToObject(ctx context.Context, store *objectstore.Store, id int) (bool, error) {
	var row ChatSyncSession
	err := chatSyncDB().Where("id = ? AND storage = ?", id, StorageDatabase).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	object, err := StoreChatSyncContent(ctx, store, row.UserId, row.SessionId, string(row.Content))
	if err != nil {
		return false, err
	}
	moved := false
	err = chatSyncDB().Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&ChatSyncSession{}).
			Where("id = ? AND storage = ? AND content_hash = ? AND updated_at = ?", row.Id, StorageDatabase, row.ContentHash, row.UpdatedAt).
			Updates(map[string]any{"storage": StorageObject, "object_key": object.Key, "content": LongText(""), "size": object.Size})
		if result.Error != nil || result.RowsAffected != 1 {
			return result.Error
		}
		moved = true
		return consumeObjectUploads(tx, []int{object.UploadID})
	})
	return moved && err == nil, err
}
