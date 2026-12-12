package model

import (
	"fmt"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TopUpPromotionBonus is the gift credit a top-up promotion granted a user in
// one settlement. A zero Quota means nothing was granted.
type TopUpPromotionBonus struct {
	UserId  int
	Name    string
	Reached float64 // the highest tier amount newly reached
	Quota   int
}

// paidTopUpCreditedQuota is the wallet quota a successful paid top-up
// credited, by the same rule each provider's settlement uses.
func paidTopUpCreditedQuota(topUp TopUp) int64 {
	var quota decimal.Decimal
	switch topUp.PaymentProvider {
	case PaymentProviderBalance:
		return 0
	case PaymentProviderStripe:
		quota = decimal.NewFromFloat(topUp.Money).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	case PaymentProviderCreem:
		quota = decimal.NewFromInt(topUp.Amount)
	default:
		quota = decimal.NewFromInt(topUp.Amount).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	}
	if quota.Sign() <= 0 {
		return 0
	}
	return quota.IntPart()
}

// topUpPromotionPaidQuota adds up the quota the user's paid wallet top-ups
// created in the promotion period credited. Subscription purchases, which
// also leave a top-up row, are not top-ups.
func topUpPromotionPaidQuota(tx *gorm.DB, userId int, setting operation_setting.TopUpPromotionSetting) (int64, error) {
	var topUps []TopUp
	if err := tx.Select("trade_no", "amount", "money", "payment_provider").
		Where("user_id = ? AND status = ? AND create_time >= ? AND create_time <= ?", userId, common.TopUpStatusSuccess, setting.StartTime, setting.EndTime).
		Find(&topUps).Error; err != nil {
		return 0, err
	}
	if len(topUps) == 0 {
		return 0, nil
	}
	tradeNos := make([]string, 0, len(topUps))
	for _, topUp := range topUps {
		tradeNos = append(tradeNos, topUp.TradeNo)
	}
	var subscriptionTradeNos []string
	if err := tx.Model(&SubscriptionOrder{}).Where("trade_no IN ?", tradeNos).Pluck("trade_no", &subscriptionTradeNos).Error; err != nil {
		return 0, err
	}
	subscriptions := make(map[string]bool, len(subscriptionTradeNos))
	for _, tradeNo := range subscriptionTradeNos {
		subscriptions[tradeNo] = true
	}
	var total int64
	for _, topUp := range topUps {
		if !subscriptions[topUp.TradeNo] {
			total += paidTopUpCreditedQuota(topUp)
		}
	}
	return total, nil
}

// grantTopUpPromotionTx grants every tier of the configured top-up promotion
// that the user's paid top-ups have reached and that the user has not received
// yet. Each tier adds the difference between its bonus and the previous
// tier's, so reaching a tier leaves the user with that tier's bonus in all.
// A tier is granted once whoever runs this first, the payment callback or the
// promotion task: its gift record's key is unique, and only the run that
// inserts it adds the quota. Call it after the paying order is saved as
// successful.
func grantTopUpPromotionTx(tx *gorm.DB, userId int) (TopUpPromotionBonus, error) {
	bonus := TopUpPromotionBonus{UserId: userId}
	setting := *operation_setting.GetTopUpPromotionSetting()
	if !setting.Configured() || common.GetTimestamp() < setting.StartTime || common.QuotaPerUnit <= 0 {
		return bonus, nil
	}
	paid, err := topUpPromotionPaidQuota(tx, userId, setting)
	if err != nil || paid <= 0 {
		return bonus, err
	}
	bonus.Name = setting.Name
	quotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
	previousBonus := int64(0)
	for _, tier := range setting.ValidTiers() {
		amount := decimal.NewFromFloat(tier.Amount)
		if amount.Mul(quotaPerUnit).GreaterThan(decimal.NewFromInt(paid)) {
			break
		}
		tierBonus := amount.Mul(decimal.NewFromFloat(tier.BonusPercent)).Div(decimal.NewFromInt(100)).Mul(quotaPerUnit).IntPart()
		increment := tierBonus - previousBonus
		previousBonus = max(previousBonus, tierBonus)
		if increment <= 0 {
			continue
		}
		record := GiftQuotaRecord{
			UserId:    userId,
			Source:    GiftSourceTopUp,
			Quota:     int(increment),
			RefKey:    fmt.Sprintf("topup-promo:%d:%d:%s", setting.StartTime, userId, strconv.FormatFloat(tier.Amount, 'f', -1, 64)),
			CreatedAt: common.GetTimestamp(),
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
		if result.Error != nil {
			return bonus, result.Error
		}
		if result.RowsAffected == 1 {
			bonus.Quota += int(increment)
			bonus.Reached = tier.Amount
		}
	}
	if bonus.Quota > 0 {
		if err := creditTopUpQuota(tx, userId, bonus.Quota, nil); err != nil {
			return bonus, err
		}
	}
	return bonus, nil
}

// settle publishes a committed bonus: the user's cached quota and a log entry
// the user sees.
func (bonus TopUpPromotionBonus) settle() {
	if bonus.Quota <= 0 {
		return
	}
	syncCreditUserQuotaCache(bonus.UserId, bonus.Quota, common.LogText("topup promotion"))
	RecordLog(bonus.UserId, LogTypeSystem, common.NewMessage("Top-up promotion {{name}}: cumulative top-up reached {{amount}}, bonus added: {{quota}}", map[string]any{
		"name":   bonus.Name,
		"amount": strconv.FormatFloat(bonus.Reached, 'f', -1, 64),
		"quota":  logger.FormatQuota(bonus.Quota),
	}))
}

// GrantTopUpPromotion grants the user the promotion tiers their paid top-ups
// have reached and they have not received yet. The promotion task uses it for
// orders whose payment settled before the promotion was configured.
func GrantTopUpPromotion(userId int) (TopUpPromotionBonus, error) {
	var bonus TopUpPromotionBonus
	err := DB.Transaction(func(tx *gorm.DB) error {
		var err error
		bonus, err = grantTopUpPromotionTx(tx, userId)
		return err
	})
	if err != nil {
		return TopUpPromotionBonus{}, err
	}
	bonus.settle()
	return bonus, nil
}

// ListTopUpPromotionUserIds lists the users with a successful top-up created
// in the configured promotion period.
func ListTopUpPromotionUserIds() ([]int, error) {
	setting := *operation_setting.GetTopUpPromotionSetting()
	if !setting.Configured() {
		return nil, nil
	}
	var userIds []int
	err := DB.Model(&TopUp{}).
		Where("status = ? AND create_time >= ? AND create_time <= ?", common.TopUpStatusSuccess, setting.StartTime, setting.EndTime).
		Distinct("user_id").Pluck("user_id", &userIds).Error
	return userIds, err
}
