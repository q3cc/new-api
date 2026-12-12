package model

import (
	"os"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// legacyGiftRedemption is the redemptions table as released before codes
// could be marked as gifts.
type legacyGiftRedemption struct {
	Id             int
	Key            string `gorm:"type:char(32);uniqueIndex"`
	RedemptionType string `gorm:"type:varchar(32);not null;default:'balance'"`
	Status         int
	Name           string
	Quota          int
	UsedUserId     int
	RedeemedTime   int64
	DeletedAt      gorm.DeletedAt `gorm:"index"`
}

func (legacyGiftRedemption) TableName() string { return "redemptions" }

// TestGiftQuotaSummaryDatabaseMatrix checks that the gift total counts every
// wallet gift exactly once, on every supported database and after upgrading
// a redemptions table that predates the gift flag.
func TestGiftQuotaSummaryDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)

			tables := []any{&User{}, &GiftQuotaRecord{}, &TrialCreditGrant{}, &LotteryPrize{}, &LotteryEntry{}, &Checkin{}, &Redemption{}}
			oldDB, oldType, oldOptions := DB, common.MainDatabaseType(), common.OptionMap
			oldSignup, oldInvitee := common.QuotaForNewUser, common.QuotaForInvitee
			oldPayment := *operation_setting.GetPaymentSetting()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			common.OptionMap = map[string]string{}
			t.Cleanup(func() {
				assert.NoError(t, db.Migrator().DropTable(tables...))
				DB = oldDB
				common.SetMainDatabaseType(oldType)
				common.OptionMap = oldOptions
				common.QuotaForNewUser, common.QuotaForInvitee = oldSignup, oldInvitee
				*operation_setting.GetPaymentSetting() = oldPayment
				assert.NoError(t, sqlDB.Close())
			})

			versionSQL := "SELECT version()"
			if dialect == "sqlite" {
				versionSQL = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("database version: %s", version)

			// Upgrade path: a used code from before the gift flag existed must
			// read back as a non-gift code.
			require.NoError(t, db.Migrator().DropTable(tables...))
			require.NoError(t, db.AutoMigrate(&legacyGiftRedemption{}))
			for range 2 {
				require.NoError(t, db.AutoMigrate(tables...))
			}

			common.QuotaForNewUser, common.QuotaForInvitee = 100, 150
			operation_setting.GetPaymentSetting().ComplianceConfirmed = true
			operation_setting.GetPaymentSetting().ComplianceTermsVersion = operation_setting.CurrentComplianceTermsVersion
			inviter := User{Username: "gift-inviter", AffCode: "gift-inviter", Group: "default"}
			require.NoError(t, db.Create(&inviter).Error)
			owner := User{Username: "gift-owner", AffCode: "gift-owner", Group: "default", InviterId: inviter.Id}
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
				return owner.createWithRegistrationRewards(tx, inviter.Id)
			}))
			require.Equal(t, 250, owner.Quota, "registration rewards go to the wallet")
			require.NoError(t, db.Model(&User{}).Where("id = ?", owner.Id).
				Updates(map[string]any{"aff_history": 900, "aff_quota": 200}).Error)

			require.NoError(t, db.Create(&legacyGiftRedemption{Key: "legacy-used", RedemptionType: RedemptionTypeBalance, Status: common.RedemptionCodeStatusUsed, Name: "legacy", Quota: 8000, UsedUserId: owner.Id, RedeemedTime: 1}).Error)
			require.NoError(t, db.Create(&TrialCreditGrant{UserId: owner.Id, GrantKey: "affiliate:1", Quota: 100, Remaining: 100, Source: "affiliate"}).Error)
			require.NoError(t, db.Create(&GiftQuotaRecord{UserId: owner.Id, Source: GiftSourceTopUp, Quota: 40, RefKey: "topup:order-1"}).Error)

			quotaPrize := LotteryPrize{ActivityId: 1, Name: "3 credits", Type: LotteryPrizeQuota, Quota: 300}
			planPrize := LotteryPrize{ActivityId: 1, Name: "Day pass", Type: LotteryPrizeSubscription, PlanId: 1}
			require.NoError(t, db.Create(&quotaPrize).Error)
			require.NoError(t, db.Create(&planPrize).Error)
			require.NoError(t, db.Create(&[]LotteryEntry{
				{ActivityId: 1, UserId: owner.Id, PrizeId: quotaPrize.Id, PrizeType: LotteryPrizeQuota, DeliveryStatus: LotteryDeliveryDelivered},
				{ActivityId: 1, UserId: owner.Id, PrizeId: quotaPrize.Id, PrizeType: LotteryPrizeQuota, DeliveryStatus: LotteryDeliveryFailed},
				{ActivityId: 1, UserId: owner.Id, PrizeId: planPrize.Id, PrizeType: LotteryPrizeSubscription, DeliveryStatus: LotteryDeliveryDelivered},
				{ActivityId: 1, UserId: inviter.Id, PrizeId: quotaPrize.Id, PrizeType: LotteryPrizeQuota, DeliveryStatus: LotteryDeliveryDelivered},
			}).Error)
			require.NoError(t, db.Create(&[]Checkin{
				{UserId: owner.Id, CheckinDate: "2026-11-01", QuotaAwarded: 20},
				{UserId: owner.Id, CheckinDate: "2026-11-02", QuotaAwarded: 30},
				{UserId: inviter.Id, CheckinDate: "2026-11-01", QuotaAwarded: 40},
			}).Error)
			deletedGift := Redemption{Key: "gift-deleted", RedemptionType: RedemptionTypeBalance, Status: common.RedemptionCodeStatusUsed, Quota: 25, Gift: true, UsedUserId: owner.Id}
			require.NoError(t, db.Create(&[]Redemption{
				{Key: "gift-used", RedemptionType: RedemptionTypeBalance, Status: common.RedemptionCodeStatusUsed, Quota: 400, Gift: true, UsedUserId: owner.Id},
				{Key: "sold-used", RedemptionType: RedemptionTypeBalance, Status: common.RedemptionCodeStatusUsed, Quota: 1000, UsedUserId: owner.Id},
				{Key: "gift-plan", RedemptionType: RedemptionTypeSubscription, Status: common.RedemptionCodeStatusUsed, Quota: 999, Gift: true, UsedUserId: owner.Id},
				{Key: "gift-unused", RedemptionType: RedemptionTypeBalance, Status: common.RedemptionCodeStatusEnabled, Quota: 700, Gift: true},
				deletedGift,
			}).Error)
			require.NoError(t, db.Where(map[string]any{"key": "gift-deleted"}).Delete(&Redemption{}).Error)

			var legacy Redemption
			require.NoError(t, db.Where(map[string]any{"key": "legacy-used"}).First(&legacy).Error)
			assert.False(t, legacy.Gift)

			_, err = AdjustUserQuota(owner.Id, common.RoleRootUser, "add", 70, true)
			require.NoError(t, err)
			_, err = AdjustUserQuota(owner.Id, common.RoleRootUser, "add", 5, false)
			require.NoError(t, err)
			_, err = AdjustUserQuota(owner.Id, common.RoleRootUser, "subtract", 10, true)
			require.NoError(t, err)

			summary, err := GetUserGiftQuotaSummary(owner.Id)
			require.NoError(t, err)
			assert.Equal(t, []GiftQuotaItem{
				{Source: GiftSourceRegistration, Quota: 250},
				{Source: GiftSourceTopUp, Quota: 40},
				{Source: GiftSourceAffiliate, Quota: 600},
				{Source: GiftSourceLottery, Quota: 300},
				{Source: GiftSourceCheckin, Quota: 50},
				{Source: GiftSourceRedemption, Quota: 425},
				{Source: GiftSourceAdmin, Quota: 70},
			}, summary.Items)
			assert.EqualValues(t, 1735, summary.Total)

			newcomer := User{Username: "gift-none", AffCode: "gift-none", Group: "default"}
			require.NoError(t, db.Create(&newcomer).Error)
			summary, err = GetUserGiftQuotaSummary(newcomer.Id)
			require.NoError(t, err)
			assert.NotNil(t, summary.Items, "an empty summary still serializes as a list")
			assert.Empty(t, summary.Items)
			assert.Zero(t, summary.Total)

			_, err = GetUserGiftQuotaSummary(newcomer.Id + 1000)
			require.ErrorIs(t, err, gorm.ErrRecordNotFound)

			// A page of users: each summary equals the one-user result, so
			// the grouped queries never mix one user's rows into another's.
			summaries, err := GetGiftQuotaSummaries([]int{owner.Id, inviter.Id, newcomer.Id, newcomer.Id + 1000})
			require.NoError(t, err)
			require.Len(t, summaries, 3, "an unknown id is left out")
			for _, id := range []int{owner.Id, inviter.Id, newcomer.Id} {
				single, err := GetUserGiftQuotaSummary(id)
				require.NoError(t, err)
				assert.Equal(t, single, summaries[id])
			}
			assert.EqualValues(t, 1735, summaries[owner.Id].Total)
			assert.Contains(t, summaries[inviter.Id].Items, GiftQuotaItem{Source: GiftSourceLottery, Quota: 300})
			assert.Contains(t, summaries[inviter.Id].Items, GiftQuotaItem{Source: GiftSourceCheckin, Quota: 40})
		})
	}
}

// topUpPromotionForTest configures the Double 12 promotion: 5% of each tier
// from 10 to 500, judged on the cumulative top-up from an hour ago to an
// hour from now, at 500000 quota per unit.
func topUpPromotionForTest(t *testing.T, enabled bool) int64 {
	t.Helper()
	truncateTables(t)
	t.Cleanup(func() { DB.Exec("DELETE FROM gift_quota_records") })
	setting := operation_setting.GetTopUpPromotionSetting()
	oldSetting, oldQuotaPerUnit := *setting, common.QuotaPerUnit
	t.Cleanup(func() { *setting, common.QuotaPerUnit = oldSetting, oldQuotaPerUnit })
	common.QuotaPerUnit = 500000
	now := common.GetTimestamp()
	tiers := make([]operation_setting.TopUpPromotionTier, 0, 6)
	for _, amount := range []float64{10, 50, 100, 200, 400, 500} {
		tiers = append(tiers, operation_setting.TopUpPromotionTier{Amount: amount, BonusPercent: 5})
	}
	*setting = operation_setting.TopUpPromotionSetting{Enabled: enabled, Name: "Double 12", StartTime: now - 3600, EndTime: now + 3600, Tiers: tiers}
	return now
}

func payEpayTopUpForPromotionTest(t *testing.T, userId int, tradeNo string, amount int64) {
	t.Helper()
	money := strconv.FormatInt(amount, 10) + ".00"
	require.NoError(t, (&TopUp{UserId: userId, Amount: amount, Money: float64(amount), TradeNo: tradeNo, PaymentMethod: "alipay", PaymentProvider: PaymentProviderEpay, EpayVersionId: 1, EpayMoney: money, CreateTime: common.GetTimestamp(), Status: common.TopUpStatusPending}).Insert())
	_, err := RechargeEpay(tradeNo, "alipay", "127.0.0.1", EpayVerification{VersionId: 1, Method: "alipay", Money: money})
	require.NoError(t, err)
}

func topUpPromotionGiftForTest(t *testing.T, userId int) int64 {
	t.Helper()
	var total int64
	require.NoError(t, DB.Model(&GiftQuotaRecord{}).Where("user_id = ? AND source = ?", userId, GiftSourceTopUp).Select("COALESCE(SUM(quota), 0)").Scan(&total).Error)
	return total
}

// A top-up promotion judges tiers on the cumulative paid top-up in its period:
// each reached tier is granted once, as the difference from the tier below,
// so topping up 500 in all yields 525. Top-ups before the period and
// subscription purchases do not count.
func TestTopUpPromotionGrantsTiersOnCumulativeTopUp(t *testing.T) {
	now := topUpPromotionForTest(t, true)
	user := insertUserForPaymentGuardTest(t, 801, 0)
	require.NoError(t, (&TopUp{UserId: user.Id, Amount: 400, Money: 400, TradeNo: "PROMO-BEFORE", PaymentProvider: PaymentProviderEpay, CreateTime: now - 7200, Status: common.TopUpStatusSuccess}).Insert())
	require.NoError(t, (&TopUp{UserId: user.Id, Money: 100, TradeNo: "PROMO-SUB", PaymentProvider: PaymentProviderStripe, CreateTime: now, Status: common.TopUpStatusSuccess}).Insert())
	require.NoError(t, (&SubscriptionOrder{UserId: user.Id, PlanId: 1, Money: 100, TradeNo: "PROMO-SUB", PaymentProvider: PaymentProviderStripe, Status: common.TopUpStatusSuccess, CreateTime: now}).Insert())

	payEpayTopUpForPromotionTest(t, user.Id, "PROMO-A", 30)
	assert.Equal(t, 30*500000+250000, getUserQuotaForPaymentGuardTest(t, user.Id), "30 reaches the 10 tier: 0.5")

	payEpayTopUpForPromotionTest(t, user.Id, "PROMO-B", 80)
	assert.Equal(t, 110*500000+2500000, getUserQuotaForPaymentGuardTest(t, user.Id), "110 reaches the 50 and 100 tiers: 5 in all")

	payEpayTopUpForPromotionTest(t, user.Id, "PROMO-C", 390)
	assert.Equal(t, 500*500000+12500000, getUserQuotaForPaymentGuardTest(t, user.Id), "500 reaches every tier: 25 in all, 525 with the top-ups")
	assert.Equal(t, int64(12500000), topUpPromotionGiftForTest(t, user.Id))

	payEpayTopUpForPromotionTest(t, user.Id, "PROMO-D", 100)
	bonus, err := GrantTopUpPromotion(user.Id)
	require.NoError(t, err)
	assert.Zero(t, bonus.Quota)
	assert.Equal(t, 600*500000+12500000, getUserQuotaForPaymentGuardTest(t, user.Id), "past the top tier nothing more is granted")
	assert.Equal(t, int64(12500000), topUpPromotionGiftForTest(t, user.Id))

	progress, err := GetTopUpPromotionProgress(user.Id)
	require.NoError(t, err)
	assert.True(t, progress.Active)
	assert.Equal(t, 600.0, progress.PaidAmount)
	assert.Equal(t, 25.0, progress.BonusAmount)
	require.Len(t, progress.Tiers, 6)
	assert.Equal(t, TopUpPromotionTierView{Amount: 10, BonusPercent: 5, Bonus: 0.5}, progress.Tiers[0])
	assert.Equal(t, TopUpPromotionTierView{Amount: 500, BonusPercent: 5, Bonus: 25}, progress.Tiers[5])
}

// Top-ups paid in the period before the promotion was switched on are
// granted by the promotion task, once.
func TestTopUpPromotionGrantsEarlierTopUpsOnce(t *testing.T) {
	topUpPromotionForTest(t, false)
	user := insertUserForPaymentGuardTest(t, 802, 0)
	payEpayTopUpForPromotionTest(t, user.Id, "PROMO-EARLY", 100)
	assert.Equal(t, 100*500000, getUserQuotaForPaymentGuardTest(t, user.Id))
	progress, err := GetTopUpPromotionProgress(user.Id)
	require.NoError(t, err)
	assert.False(t, progress.Active, "a promotion that is switched off shows no progress")

	operation_setting.GetTopUpPromotionSetting().Enabled = true
	userIds, err := ListTopUpPromotionUserIds()
	require.NoError(t, err)
	assert.Equal(t, []int{user.Id}, userIds)
	for range 2 {
		_, err := GrantTopUpPromotion(user.Id)
		require.NoError(t, err)
	}
	assert.Equal(t, 100*500000+2500000, getUserQuotaForPaymentGuardTest(t, user.Id))
	assert.Equal(t, int64(2500000), topUpPromotionGiftForTest(t, user.Id))
}
