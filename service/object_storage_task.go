package service

import (
	"context"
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
