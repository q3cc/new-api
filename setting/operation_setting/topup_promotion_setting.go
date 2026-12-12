package operation_setting

import (
	"math"
	"slices"

	"github.com/QuantumNous/new-api/setting/config"
)

// TopUpPromotionTier is one step of a top-up promotion: once a user's paid
// top-ups in the promotion period add up to Amount, they receive
// BonusPercent of Amount as gift credit.
type TopUpPromotionTier struct {
	Amount       float64 `json:"amount"`        // cumulative top-up amount, in top-up amount units
	BonusPercent float64 `json:"bonus_percent"` // share of Amount given as gift credit
}

// TopUpPromotionSetting configures a top-up promotion that rewards the
// cumulative amount a user tops up in a period. Each reached tier is granted
// once, so a user who reaches the top tier holds that tier's bonus in all.
type TopUpPromotionSetting struct {
	Enabled   bool                 `json:"enabled"`
	Name      string               `json:"name"`
	StartTime int64                `json:"start_time"` // unix seconds, inclusive
	EndTime   int64                `json:"end_time"`   // unix seconds, inclusive
	Tiers     []TopUpPromotionTier `json:"tiers"`
}

var topUpPromotionSetting = TopUpPromotionSetting{
	Tiers: []TopUpPromotionTier{},
}

func init() {
	config.GlobalConfig.Register("topup_promotion_setting", &topUpPromotionSetting)
}

func GetTopUpPromotionSetting() *TopUpPromotionSetting {
	return &topUpPromotionSetting
}

// ValidTiers returns the usable tiers by ascending amount: positive amounts
// and percents, one tier per amount.
func (s TopUpPromotionSetting) ValidTiers() []TopUpPromotionTier {
	tiers := make([]TopUpPromotionTier, 0, len(s.Tiers))
	for _, tier := range s.Tiers {
		if math.IsNaN(tier.Amount) || math.IsInf(tier.Amount, 0) || tier.Amount <= 0 {
			continue
		}
		if math.IsNaN(tier.BonusPercent) || tier.BonusPercent <= 0 || tier.BonusPercent > 100 {
			continue
		}
		if slices.ContainsFunc(tiers, func(t TopUpPromotionTier) bool { return t.Amount == tier.Amount }) {
			continue
		}
		tiers = append(tiers, tier)
	}
	slices.SortFunc(tiers, func(a, b TopUpPromotionTier) int {
		switch {
		case a.Amount < b.Amount:
			return -1
		case a.Amount > b.Amount:
			return 1
		}
		return 0
	})
	return tiers
}

// Configured reports whether the promotion is switched on with a period and
// at least one usable tier.
func (s TopUpPromotionSetting) Configured() bool {
	return s.Enabled && s.StartTime > 0 && s.EndTime >= s.StartTime && len(s.ValidTiers()) > 0
}
