package service

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/objectstore"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	objectStorageTickInterval = 10 * time.Minute
	objectStorageBatch        = 200
	// A failed removal waits objectDeletionBackoff per attempt, at most a day.
	objectDeletionBackoff    = 10 * time.Minute
	objectDeletionMaxBackoff = 24 * time.Hour
)

var (
	objectStorageTaskOnce    sync.Once
	objectStorageTaskRunning atomic.Bool
)

// StartObjectStorageTask removes, every ten minutes on the master node,
// uploads nobody committed and the objects queued for removal. Without a
// configured bucket the queue waits.
func StartObjectStorageTask() {
	objectStorageTaskOnce.Do(func() {
		if !common.IsMasterNode {
			return
		}
		gopool.Go(func() {
			if store := objectstore.Current(); store != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				if err := store.HeadBucket(ctx); err != nil {
					logger.LogWarn(ctx, common.LogText("object storage bucket check failed: %v", err))
				}
				cancel()
			}
			ticker := time.NewTicker(objectStorageTickInterval)
			defer ticker.Stop()
			if !runBackgroundRound(cleanObjectStorage) {
				return
			}
			for range ticker.C {
				if !objectStorageTaskRunning.CompareAndSwap(false, true) {
					continue
				}
				running := runBackgroundRound(cleanObjectStorage)
				objectStorageTaskRunning.Store(false)
				if !running {
					return
				}
			}
		})
	})
}

func cleanObjectStorage() {
	store := objectstore.Current()
	if store == nil {
		return
	}
	ctx := context.Background()
	if err := RemoveExpiredObjectUploads(ctx, store, time.Now()); err != nil {
		logger.LogWarn(ctx, common.LogText("object upload cleanup failed: %v", err))
	}
	if err := RunObjectDeletions(ctx, store, time.Now()); err != nil {
		logger.LogWarn(ctx, common.LogText("object deletion queue failed: %v", err))
	}
	if err := MoveContentToObjects(ctx, time.Now().Add(objectMigrationBudget)); err != nil {
		logger.LogWarn(ctx, common.LogText("moving content to object storage failed: %v", err))
	}
	if last := lastSegmentSweep.Load(); time.Since(time.Unix(last, 0)) >= playgroundSweepInterval {
		if err := SweepPlaygroundSegments(ctx, store, time.Now()); err != nil {
			logger.LogWarn(ctx, common.LogText("playground segment sweep failed: %v", err))
		} else {
			lastSegmentSweep.Store(time.Now().Unix())
		}
	}
}

const (
	// objectMigrationBudget bounds how long one round moves content.
	objectMigrationBudget = 5 * time.Minute
	// playgroundSweepInterval is how often the bucket sweep runs, and
	// playgroundSweepWindow how far back it looks at written conversations.
	playgroundSweepInterval = 24 * time.Hour
	playgroundSweepWindow   = 3 * 24 * time.Hour
)

var lastSegmentSweep atomic.Int64

// MoveContentToObjects moves chat sessions and playground conversations kept
// in the database to the bucket, for each feature whose storage is on,
// until none is left or the deadline passes. One that fails to move stays
// in the database and is tried again next round.
func MoveContentToObjects(ctx context.Context, deadline time.Time) error {
	if store := objectstore.SyncStore(); store != nil {
		afterID := 0
		for time.Now().Before(deadline) {
			ids, err := model.ChatSyncSessionsInDatabase(afterID, objectStorageBatch)
			if err != nil || len(ids) == 0 {
				if err != nil {
					return err
				}
				break
			}
			for _, id := range ids {
				afterID = id
				if _, err := model.MoveChatSyncSessionToObject(ctx, store, id); err != nil {
					return err
				}
			}
		}
	}
	if store := objectstore.PlaygroundStore(); store != nil {
		var afterID int64
		for time.Now().Before(deadline) {
			ids, err := model.PlaygroundConversationsInDatabase(afterID, objectStorageBatch)
			if err != nil || len(ids) == 0 {
				return err
			}
			for _, id := range ids {
				afterID = id
				if _, err := model.MovePlaygroundConversationToObjects(store, id); err != nil {
					if errors.Is(err, model.ErrPlaygroundDamaged) || errors.Is(err, model.ErrPlaygroundInvalid) {
						// A damaged document stays as it is; opening it reports it.
						continue
					}
					return err
				}
			}
		}
	}
	return nil
}

// SweepPlaygroundSegments removes segment objects that no conversation lists
// any more, from conversations written recently: only a write leaves
// segments behind. An object goes only once it is old enough that no
// commit can still take it, and only the versions listed, so one uploaded
// again during the sweep stays.
func SweepPlaygroundSegments(ctx context.Context, store *objectstore.Store, now time.Time) error {
	since := now.Add(-playgroundSweepWindow).UnixMilli()
	cutoff := now.Add(-model.PlaygroundSegmentOrphanAge)
	var afterID int64
	for {
		rows, err := model.RecentObjectPlaygroundConversations(since, afterID, objectStorageBatch)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, row := range rows {
			afterID = row.Id
			versions, err := store.ListVersions(ctx, model.PlaygroundConversationPrefix(row.UserId, row.Id)+"seg/")
			if err != nil {
				return err
			}
			// The list is read after the bucket, so a segment committed
			// meanwhile is seen as listed.
			listed, err := model.PlaygroundSegmentHashes(row.Id)
			if err != nil {
				return err
			}
			newest := map[string]time.Time{}
			for _, version := range versions {
				if version.LastModified.After(newest[version.Key]) {
					newest[version.Key] = version.LastModified
				}
			}
			var orphans []objectstore.ObjectVersion
			for _, version := range versions {
				hash := strings.TrimSuffix(path.Base(version.Key), ".json.gz")
				if !listed[hash] && newest[version.Key].Before(cutoff) {
					orphans = append(orphans, version)
				}
			}
			if err := store.DeleteVersions(ctx, orphans); err != nil {
				return err
			}
		}
		if len(rows) < objectStorageBatch {
			return nil
		}
	}
}

// RemoveExpiredObjectUploads removes the objects of expired upload links that
// nothing references, then their records.
func RemoveExpiredObjectUploads(ctx context.Context, store *objectstore.Store, now time.Time) error {
	for {
		uploads, err := model.ExpiredObjectUploads(now.Unix(), objectStorageBatch)
		if err != nil || len(uploads) == 0 {
			return err
		}
		var orphans []string
		ids := make([]int, 0, len(uploads))
		for _, upload := range uploads {
			referenced, err := model.ObjectKeyReferenced(upload.ObjectKey)
			if err != nil {
				return err
			}
			if !referenced {
				orphans = append(orphans, upload.ObjectKey)
			}
			ids = append(ids, upload.Id)
		}
		if err := store.DeleteKeys(ctx, orphans); err != nil {
			return err
		}
		if err := model.DeleteObjectUploads(ids); err != nil {
			return err
		}
		if len(uploads) < objectStorageBatch {
			return nil
		}
	}
}

// RunObjectDeletions works through the due removals once. An object is left
// alone if metadata references it again; a failed removal is retried later.
func RunObjectDeletions(ctx context.Context, store *objectstore.Store, now time.Time) error {
	rows, err := model.DueObjectDeletions(now.Unix(), objectStorageBatch)
	if err != nil {
		return err
	}
	for _, row := range rows {
		err := removeQueuedObject(ctx, store, row.ObjectKey)
		if err == nil {
			if err := model.FinishObjectDeletion(row.Id); err != nil {
				return err
			}
			continue
		}
		attempts := row.Attempts + 1
		wait := min(time.Duration(attempts)*objectDeletionBackoff, objectDeletionMaxBackoff)
		logger.LogWarn(ctx, common.LogText("object deletion attempt %d failed: %v", attempts, err))
		if err := model.RetryObjectDeletion(row.Id, attempts, now.Add(wait).Unix()); err != nil {
			return err
		}
	}
	return nil
}

func removeQueuedObject(ctx context.Context, store *objectstore.Store, key string) error {
	if strings.HasSuffix(key, "/") {
		return store.DeletePrefix(ctx, key)
	}
	referenced, err := model.ObjectKeyReferenced(key)
	if err != nil || referenced {
		return err
	}
	return store.DeleteKeys(ctx, []string{key})
}
