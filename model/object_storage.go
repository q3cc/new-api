package model

import (
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/pkg/objectstore"
	"gorm.io/gorm"
)

// Content storage of a chat sync session or playground conversation.
const (
	StorageDatabase = "db"
	StorageObject   = "s3"
)

// Purposes of a signed upload.
const (
	ObjectUploadSyncSession       = "sync_session"
	ObjectUploadPlaygroundSegment = "pg_segment"
)

// ObjectUpload records a signed upload link. A client may upload and never
// commit; once the record expires, the cleanup task removes the object unless
// something references it.
type ObjectUpload struct {
	Id        int    `json:"-"`
	UserId    int    `json:"-" gorm:"not null;index:idx_object_upload_user_purpose,priority:1"`
	Purpose   string `json:"-" gorm:"type:varchar(32);not null;index:idx_object_upload_user_purpose,priority:2"`
	ObjectKey string `json:"-" gorm:"type:varchar(255);not null"`
	Size      int64  `json:"-" gorm:"type:bigint;not null"`
	Sha256    string `json:"-" gorm:"type:char(64);not null"`
	ExpiresAt int64  `json:"-" gorm:"type:bigint;not null;index"`
	CreatedAt int64  `json:"-" gorm:"type:bigint;not null;autoCreateTime:false"`
}

// ObjectDeletion is a queued removal from the bucket. ObjectKey is one object,
// removed only while nothing references it, or a prefix ending in "/",
// removed with every version. The queue survives restarts and bucket outages.
type ObjectDeletion struct {
	Id        int    `json:"-"`
	ObjectKey string `json:"-" gorm:"type:varchar(512);not null"`
	Attempts  int    `json:"-" gorm:"not null;default:0"`
	NextAt    int64  `json:"-" gorm:"type:bigint;not null;index"`
	CreatedAt int64  `json:"-" gorm:"type:bigint;not null;autoCreateTime:false"`
}

// RecordObjectUploads stores the signed uploads of one request.
func RecordObjectUploads(uploads []ObjectUpload) error {
	if len(uploads) == 0 {
		return nil
	}
	return DB.Create(&uploads).Error
}

// QueueObjectDeletionsWithTx queues keys or prefixes for removal.
func QueueObjectDeletionsWithTx(tx *gorm.DB, now int64, keys ...string) error {
	rows := make([]ObjectDeletion, 0, len(keys))
	for _, key := range keys {
		if key != "" {
			rows = append(rows, ObjectDeletion{ObjectKey: key, NextAt: now, CreatedAt: now})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Create(&rows).Error
}

var ErrObjectUploadMissing = errors.New("object upload is no longer pending")

// PendingObjectUpload resolves an intent from server records. Older clients
// only echo the hashes, so match their latest pending upload of these bytes.
func PendingObjectUpload(userID int, purpose, logical, sha string, size int64, generation string) (*ObjectUpload, error) {
	var uploads []ObjectUpload
	query := DB.Where("user_id = ? AND purpose = ? AND sha256 = ? AND size = ? AND expires_at >= ?", userID, purpose, sha, size, time.Now().Unix())
	if generation != "" {
		query = query.Where("object_key = ?", objectstore.VersionedKey(logical, generation))
	}
	if err := query.Order("id DESC").Find(&uploads).Error; err != nil {
		return nil, err
	}
	for _, u := range uploads {
		if version, ok := objectstore.Generation(u.ObjectKey, logical); ok && version != "" && (generation == "" || version == generation) {
			return &u, nil
		}
	}
	return nil, ErrObjectUploadMissing
}

// A generation can be published only once. The publisher and cleanup
// compete for the same rows and commit their changes in one transaction.
func consumeObjectUploads(tx *gorm.DB, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	result := tx.Where("id IN ? AND expires_at >= ?", ids, time.Now().Unix()).Delete(&ObjectUpload{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		return ErrObjectUploadMissing
	}
	return nil
}

// QueueExpiredObjectUploads moves expired intents to the durable deletion
// queue. No object is removed before the claim has committed.
func QueueExpiredObjectUploads(now int64, limit int) (int, error) {
	var uploads []ObjectUpload
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where("expires_at < ?", now).Order("id").Limit(limit).Find(&uploads).Error; err != nil || len(uploads) == 0 {
			return err
		}
		ids := make([]int, len(uploads))
		keys := make([]string, len(uploads))
		for i, u := range uploads {
			ids[i], keys[i] = u.Id, u.ObjectKey
		}
		if err := tx.Where("id IN ?", ids).Delete(&ObjectUpload{}).Error; err != nil {
			return err
		}
		return QueueObjectDeletionsWithTx(tx, now, keys...)
	})
	return len(uploads), err
}

// DueObjectDeletions returns up to limit queued removals due by now.
func DueObjectDeletions(now int64, limit int) ([]ObjectDeletion, error) {
	rows := []ObjectDeletion{}
	err := DB.Where("next_at <= ?", now).Order("id").Limit(limit).Find(&rows).Error
	return rows, err
}

// FinishObjectDeletion drops a done removal from the queue.
func FinishObjectDeletion(id int) error {
	return DB.Where("id = ?", id).Delete(&ObjectDeletion{}).Error
}

// RetryObjectDeletion postpones a failed removal.
func RetryObjectDeletion(id int, attempts int, nextAt int64) error {
	return DB.Model(&ObjectDeletion{}).Where("id = ?", id).
		Updates(map[string]any{"attempts": attempts, "next_at": nextAt}).Error
}

// PendingObjectDeletions counts the queued removals.
func PendingObjectDeletions() (int64, error) {
	var count int64
	err := DB.Model(&ObjectDeletion{}).Count(&count).Error
	return count, err
}

var (
	syncObjectKeyPattern       = regexp.MustCompile(`^u/(\d+)/sync/([A-Za-z0-9_-]{1,64})/(?:[0-9a-f]{32}/)?[0-9a-f]{64}\.gz$`)
	playgroundObjectKeyPattern = regexp.MustCompile(`^u/(\d+)/pg/(\d+)/seg/(?:[0-9a-f]{32}/)?[0-9a-f]{64}\.json\.gz$`)
)

// ObjectKeyReferenced reports whether stored metadata still points at key.
// Keys of an unknown shape count as referenced, so they are never removed.
func ObjectKeyReferenced(key string) (bool, error) {
	if match := syncObjectKeyPattern.FindStringSubmatch(key); match != nil {
		userID, err := strconv.Atoi(match[1])
		if err != nil {
			return true, err
		}
		var count int64
		err = chatSyncDB().Model(&ChatSyncSession{}).
			Where("user_id = ? AND session_id = ? AND object_key = ?", userID, match[2], key).
			Count(&count).Error
		return count > 0, err
	}
	if match := playgroundObjectKeyPattern.FindStringSubmatch(key); match != nil {
		id, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			return true, err
		}
		keys, err := PlaygroundSegmentKeys(id)
		return keys[key], err
	}
	return true, nil
}

// userObjectPrefixWithTx queues the removal of everything a deleted user kept
// in the bucket. A configured bucket counts even while storage is off: rows
// moved back to the database no longer show what they left there.
func userObjectPrefixWithTx(tx *gorm.DB, userID int, now int64) error {
	var lastExpiry int64
	if err := tx.Model(&ObjectUpload{}).Where("user_id = ?", userID).
		Select("COALESCE(MAX(expires_at), 0)").Scan(&lastExpiry).Error; err != nil {
		return err
	}
	store := objectstore.ReadStore()
	if store == nil && lastExpiry == 0 {
		var count int64
		if err := tx.Model(&ChatSyncSession{}).Where("user_id = ? AND storage = ?", userID, StorageObject).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			if err := tx.Model(&PlaygroundConversation{}).Unscoped().Where("user_id = ? AND storage = ?", userID, StorageObject).Count(&count).Error; err != nil {
				return err
			}
		}
		if count == 0 {
			return nil
		}
	}
	// Retire the intents so they cannot be committed after deletion. A PUT
	// already in flight can still finish after the first prefix deletion.
	if err := tx.Where("user_id = ?", userID).Delete(&ObjectUpload{}).Error; err != nil {
		return err
	}
	// Even a consumed intent may have a signed URL that is still valid.
	// Allow the same grace period as a new upload and honor older, longer
	// expirations if the configured TTL has since been reduced.
	grace := time.Hour
	if store != nil {
		grace += store.TTL()
	}
	prefix := objectstore.UserPrefix(userID)
	return tx.Create(&[]ObjectDeletion{
		{ObjectKey: prefix, CreatedAt: now, NextAt: now},
		{ObjectKey: prefix, CreatedAt: now, NextAt: max(now+int64(grace/time.Second), lastExpiry) + 1},
	}).Error
}
