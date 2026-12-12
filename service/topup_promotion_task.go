package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	topUpPromotionTickInterval = 5 * time.Minute
	// Payments for orders created in the period can settle after it ends,
	// for example when an administrator completes a late order.
	topUpPromotionGraceSeconds = 24 * 3600
)

var (
	topUpPromotionTaskOnce    sync.Once
	topUpPromotionTaskRunning atomic.Bool
)

// StartTopUpPromotionTask grants top-up promotion tiers every few minutes on
// the master node. Payments grant their tiers as they settle; this catches the
// top-ups paid before the promotion was configured.
func StartTopUpPromotionTask() {
	topUpPromotionTaskOnce.Do(func() {
		if !common.IsMasterNode {
			return
		}
		gopool.Go(func() {
			ticker := time.NewTicker(topUpPromotionTickInterval)
			defer ticker.Stop()
			for range ticker.C {
				if !topUpPromotionTaskRunning.CompareAndSwap(false, true) {
					continue
				}
				running := runBackgroundRound(func() { GrantDueTopUpPromotions(common.GetTimestamp()) })
				topUpPromotionTaskRunning.Store(false)
				if !running {
					return
				}
			}
		})
	})
}

// GrantDueTopUpPromotions grants every user with a top-up in the promotion
// period the tiers they have reached and not received yet.
func GrantDueTopUpPromotions(now int64) {
	setting := *operation_setting.GetTopUpPromotionSetting()
	if !setting.Configured() || now < setting.StartTime || now > setting.EndTime+topUpPromotionGraceSeconds {
		return
	}
	ctx := context.Background()
	userIds, err := model.ListTopUpPromotionUserIds()
	if err != nil {
		logger.LogWarn(ctx, common.LogText("topup promotion task failed to list users: %v", err))
		return
	}
	for _, userId := range userIds {
		if _, err := model.GrantTopUpPromotion(userId); err != nil {
			logger.LogWarn(ctx, common.LogText("failed to grant topup promotion to user %d: %v", userId, err))
		}
	}
}
