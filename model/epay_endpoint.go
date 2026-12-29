package model

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const epayConfigLockKey = "EpayEndpointsMigrated"

var ErrEpayDailyLimitExceeded = common.NewMessage("This payment service has exceeded its daily limit. Please choose another payment method.")

var epayConfigMutex sync.Mutex
var epayEndpointIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// MySQL option keys can compare equal despite differences in case, accents or
// trailing spaces. Such aliases must not bypass the canonical write handlers.
func rejectEpayOptionAlias(key string) error {
	controlled := []string{"PayMethods", "PayAddress", "EpayId", "EpayKey", epayConfigLockKey}
	for _, canonical := range controlled {
		if key != canonical && strings.EqualFold(strings.TrimSpace(key), canonical) {
			return errors.New("支付配置键无效")
		}
	}
	if !common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return nil
	}
	var stored Option
	if err := DB.Select(commonKeyCol).Where(commonKeyCol+" = ?", key).Find(&stored).Error; err != nil {
		return err
	}
	if stored.Key != key && slices.Contains(controlled, stored.Key) {
		return errors.New("支付配置键无效")
	}
	return nil
}

type EpayEndpoint struct {
	Id              string `json:"id" gorm:"primaryKey;size:64"`
	Name            string `json:"name" gorm:"size:128"`
	Enabled         bool   `json:"enabled"`
	VersionId       int    `json:"-"`
	DailyLimitCents int64  `json:"-" gorm:"not null;default:0"`
}

type EpayEndpointVersion struct {
	Id         int    `json:"-"`
	EndpointId string `json:"-" gorm:"size:64;index"`
	Address    string `json:"-" gorm:"size:2048"`
	MerchantId string `json:"-" gorm:"size:128"`
	SecretKey  string `json:"-" gorm:"type:text"`
	// Mapi asks the gateway for a payment code instead of a hosted checkout
	// page, so the console can render the QR code itself.
	Mapi bool `json:"-" gorm:"not null;default:false"`
}

type EpayEndpointConfig struct {
	Id         string  `json:"id"`
	Name       string  `json:"name"`
	Enabled    bool    `json:"enabled"`
	Address    string  `json:"address"`
	MerchantId string  `json:"merchant_id"`
	Key        *string `json:"key,omitempty"`
	HasKey     bool    `json:"has_key"`
	Mapi       bool    `json:"mapi"`
	DailyLimit float64 `json:"daily_limit"`
}

type EpayConfig struct {
	Endpoints  []EpayEndpointConfig `json:"endpoints"`
	PayMethods []map[string]string  `json:"pay_methods"`
	// Read-only totals by service ID, independent of editable settings.
	TodayCollected map[string]float64 `json:"today_collected"`
}

func IsEpayPaymentMethod(method string) bool {
	return method != "" && !slices.Contains([]string{PaymentMethodStripe, PaymentMethodCreem, PaymentMethodWaffo, PaymentMethodWaffoPancake, PaymentMethodBalance}, method)
}

func epayConfigLock(tx *gorm.DB) error {
	var option Option
	return lockForUpdate(tx).Where(commonKeyCol+" = ?", epayConfigLockKey).First(&option).Error
}

func MigrateEpayEndpoints() error {
	return DB.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)}).Transaction(func(tx *gorm.DB) error {
		marker := Option{Key: epayConfigLockKey}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&marker).Error; err != nil {
			return err
		}
		if err := epayConfigLock(tx); err != nil {
			return err
		}
		if err := tx.Where(commonKeyCol+" = ?", epayConfigLockKey).First(&marker).Error; err != nil {
			return err
		}
		if marker.Value == "1" {
			return nil
		}
		var options []Option
		if err := tx.Where(commonKeyCol+" IN ?", []string{"PayAddress", "EpayId", "EpayKey", "PayMethods"}).Find(&options).Error; err != nil {
			return err
		}
		values := map[string]string{}
		for _, option := range options {
			values[option.Key] = strings.TrimSpace(option.Value)
		}
		if values["PayAddress"] != "" && values["EpayId"] != "" && values["EpayKey"] != "" {
			version := EpayEndpointVersion{EndpointId: "legacy", Address: values["PayAddress"], MerchantId: values["EpayId"], SecretKey: values["EpayKey"]}
			if err := tx.Create(&version).Error; err != nil {
				return err
			}
			if err := tx.Create(&EpayEndpoint{Id: "legacy", Name: "Default", Enabled: true, VersionId: version.Id}).Error; err != nil {
				return err
			}
			methods := []map[string]string{}
			if err := common.UnmarshalJsonStr(operation_setting.PayMethods2JsonString(), &methods); err != nil {
				return err
			}
			if values["PayMethods"] != "" {
				if err := common.UnmarshalJsonStr(values["PayMethods"], &methods); err != nil {
					return err
				}
			}
			for _, method := range methods {
				if IsEpayPaymentMethod(method["type"]) {
					method["epay_endpoint_id"] = "legacy"
				}
			}
			encoded, err := common.Marshal(methods)
			if err != nil {
				return err
			}
			if err := tx.Save(&Option{Key: "PayMethods", Value: string(encoded)}).Error; err != nil {
				return err
			}
			for _, order := range []any{&TopUp{}, &SubscriptionOrder{}} {
				if err := tx.Model(order).Where("(payment_provider = ? OR ((payment_provider IS NULL OR payment_provider = '') AND payment_method <> '' AND payment_method NOT IN ?)) AND (epay_version_id IS NULL OR epay_version_id = 0)", PaymentProviderEpay, []string{PaymentMethodStripe, PaymentMethodCreem, PaymentMethodWaffo, PaymentMethodWaffoPancake, PaymentMethodBalance}).
					Updates(map[string]any{"epay_version_id": version.Id, "legacy_epay_callback": true, "payment_provider": PaymentProviderEpay}).Error; err != nil {
					return err
				}
			}
		}
		return tx.Model(&marker).Update("value", "1").Error
	})
}

func epayPaymentMethods(tx *gorm.DB) ([]map[string]string, error) {
	var option Option
	if err := tx.Where(commonKeyCol+" = ?", "PayMethods").First(&option).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []map[string]string{}, nil
		}
		return nil, err
	}
	var methods []map[string]string
	if err := common.UnmarshalJsonStr(option.Value, &methods); err != nil {
		return nil, err
	}
	return methods, nil
}

func GetEpayConfig() (config EpayConfig, err error) {
	config.Endpoints = []EpayEndpointConfig{}
	err = DB.Transaction(func(tx *gorm.DB) error {
		// Load the current service settings together without fetching payment keys.
		var endpoints []struct {
			EpayEndpointConfig
			VersionId       int
			DailyLimitCents int64
		}
		if err := tx.Model(&EpayEndpoint{}).
			Select("epay_endpoints.id, epay_endpoints.name, epay_endpoints.enabled, epay_endpoints.daily_limit_cents, " +
				"v.id AS version_id, v.address, v.merchant_id, v.mapi, v.secret_key <> '' AS has_key").
			Joins("LEFT JOIN epay_endpoint_versions v ON v.id = epay_endpoints.version_id").
			Order("epay_endpoints.id ASC").Scan(&endpoints).Error; err != nil {
			return err
		}
		ids := make([]string, 0, len(endpoints))
		for _, endpoint := range endpoints {
			if endpoint.VersionId == 0 {
				return gorm.ErrRecordNotFound
			}
			ids = append(ids, endpoint.Id)
			endpoint.DailyLimit = float64(endpoint.DailyLimitCents) / 100
			config.Endpoints = append(config.Endpoints, endpoint.EpayEndpointConfig)
		}
		totals, err := epayDailyReceipts(tx, ids, time.Now())
		if err != nil {
			return err
		}
		config.TodayCollected = make(map[string]float64, len(ids))
		for _, id := range ids {
			config.TodayCollected[id] = totals[id].Shift(-2).InexactFloat64()
		}
		methods, err := epayPaymentMethods(tx)
		config.PayMethods = methods
		return err
	})
	return
}

func validateEpayMethods(tx *gorm.DB, methods []map[string]string) error {
	if len(methods) > 100 {
		return errors.New("支付方式过多")
	}
	seen := map[string]bool{}
	for _, method := range methods {
		paymentType := method["type"]
		if paymentType == "" || len(paymentType) > 50 || strings.TrimSpace(method["name"]) == "" || strings.TrimSpace(paymentType) != paymentType || strings.ContainsFunc(paymentType, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return common.NewMessage("Enter a payment method name and a valid type key")
		}
		identity := EpayPaymentMethodKey(method)
		if seen[identity] {
			return common.NewMessage("This payment type is already configured for this service")
		}
		seen[identity] = true
		if !IsEpayPaymentMethod(paymentType) {
			if method["epay_endpoint_id"] != "" {
				return errors.New("该支付方式不能绑定易支付服务")
			}
			continue
		}
		var endpoint EpayEndpoint
		if err := tx.Where("id = ?", method["epay_endpoint_id"]).First(&endpoint).Error; err != nil || endpoint.Id != method["epay_endpoint_id"] {
			return errors.New("请选择有效的易支付服务")
		}
	}
	return nil
}

func SaveEpayConfig(config EpayConfig) error {
	epayConfigMutex.Lock()
	defer epayConfigMutex.Unlock()
	if len(config.Endpoints) > 100 {
		return errors.New("支付服务过多")
	}
	var encoded []byte
	err := DB.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)}).Transaction(func(tx *gorm.DB) error {
		if err := epayConfigLock(tx); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, input := range config.Endpoints {
			if !epayEndpointIDPattern.MatchString(input.Id) || seen[input.Id] {
				return errors.New("支付服务标识无效或重复")
			}
			seen[input.Id] = true
			if math.IsNaN(input.DailyLimit) || input.DailyLimit < 0 || input.DailyLimit > 999_999_999_999.99 || !decimal.NewFromFloat(input.DailyLimit).Shift(2).IsInteger() {
				return common.NewMessage("Enter an amount from 0 to 999999999999.99 with up to two decimal places")
			}
			name := strings.TrimSpace(input.Name)
			address := strings.TrimRight(strings.TrimSpace(input.Address), "/")
			merchant := strings.TrimSpace(input.MerchantId)
			u, err := url.Parse(address)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(address) > 2048 || name == "" || len(name) > 128 || merchant == "" || len(merchant) > 128 {
				return errors.New("支付服务名称、地址或商户号无效")
			}
			var endpoint EpayEndpoint
			err = tx.Where("id = ?", input.Id).First(&endpoint).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if endpoint.Id != "" && endpoint.Id != input.Id {
				return errors.New("支付服务标识不可修改")
			}
			version := EpayEndpointVersion{EndpointId: input.Id}
			if endpoint.VersionId != 0 {
				if err := tx.First(&version, endpoint.VersionId).Error; err != nil {
					return err
				}
			}
			key := version.SecretKey
			if input.Key != nil {
				key = strings.TrimSpace(*input.Key)
			}
			if key == "" || len(key) > 4096 {
				return errors.New("支付密钥不能为空或过长")
			}
			var reused int64
			if err := tx.Model(&EpayEndpointVersion{}).Where("endpoint_id <> ? AND secret_key = ?", input.Id, key).Count(&reused).Error; err != nil {
				return err
			}
			if reused != 0 {
				return errors.New("不同支付服务必须使用独立密钥")
			}
			if version.Id == 0 || version.Address != address || version.MerchantId != merchant || version.SecretKey != key || version.Mapi != input.Mapi {
				version = EpayEndpointVersion{EndpointId: input.Id, Address: address, MerchantId: merchant, SecretKey: key, Mapi: input.Mapi}
				if err := tx.Create(&version).Error; err != nil {
					return err
				}
			}
			endpoint = EpayEndpoint{
				Id: input.Id, Name: name, Enabled: input.Enabled, VersionId: version.Id,
				DailyLimitCents: decimal.NewFromFloat(input.DailyLimit).Shift(2).IntPart(),
			}
			if err := tx.Save(&endpoint).Error; err != nil {
				return err
			}
		}
		var endpoints []EpayEndpoint
		if err := tx.Find(&endpoints).Error; err != nil {
			return err
		}
		for _, endpoint := range endpoints {
			if !seen[endpoint.Id] {
				if err := tx.Model(&endpoint).Update("enabled", false).Error; err != nil {
					return err
				}
			}
		}
		if err := validateEpayMethods(tx, config.PayMethods); err != nil {
			return err
		}
		var err error
		encoded, err = common.Marshal(config.PayMethods)
		if err != nil {
			return err
		}
		return tx.Save(&Option{Key: "PayMethods", Value: string(encoded)}).Error
	})
	if err != nil {
		return err
	}
	return updateOptionMap("PayMethods", string(encoded))
}

func UpdateEpayPaymentMethods(value string) error {
	epayConfigMutex.Lock()
	defer epayConfigMutex.Unlock()
	var methods []map[string]string
	if err := common.UnmarshalJsonStr(value, &methods); err != nil {
		return err
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := epayConfigLock(tx); err != nil {
			return err
		}
		if err := validateEpayMethods(tx, methods); err != nil {
			return err
		}
		return tx.Save(&Option{Key: "PayMethods", Value: value}).Error
	}); err != nil {
		return err
	}
	return updateOptionMap("PayMethods", value)
}

// EpayPaymentMethodKey distinguishes gateway types bound to different logical services.
// It remains stable across renaming, reordering and credential rotation.
func EpayPaymentMethodKey(method map[string]string) string {
	if !IsEpayPaymentMethod(method["type"]) {
		return method["type"]
	}
	identity := sha256.Sum256([]byte(method["epay_endpoint_id"] + "\x00" + method["type"]))
	return fmt.Sprintf("epay_%x", identity)
}

type epayCheckoutEndpoint struct {
	Id              string
	VersionId       int
	Mapi            bool
	DailyLimitCents int64
	OverLimit       bool `gorm:"-"`
}

// Both the public list and order creation check the same services. Only new
// orders are gated. Callbacks always use the version stored with the order.
func epayCheckoutEndpoints(tx *gorm.DB, ids []string, now time.Time) (map[string]*epayCheckoutEndpoint, error) {
	byID := make(map[string]*epayCheckoutEndpoint)
	if len(ids) == 0 {
		return byID, nil
	}
	var endpoints []epayCheckoutEndpoint
	if err := tx.Model(&EpayEndpoint{}).
		Select("epay_endpoints.id, epay_endpoints.version_id, epay_endpoints.daily_limit_cents, v.mapi").
		Joins("JOIN epay_endpoint_versions v ON v.id = epay_endpoints.version_id AND v.endpoint_id = epay_endpoints.id").
		Where("epay_endpoints.enabled = ? AND epay_endpoints.id IN ?", true, ids).
		Scan(&endpoints).Error; err != nil {
		return nil, err
	}
	var limited []string
	for i := range endpoints {
		endpoint := &endpoints[i]
		byID[endpoint.Id] = endpoint
		if endpoint.DailyLimitCents > 0 {
			limited = append(limited, endpoint.Id)
		}
	}
	totals, err := epayDailyReceipts(tx, limited, now)
	if err != nil {
		return nil, err
	}
	for id, cents := range totals {
		endpoint := byID[id]
		if endpoint == nil {
			return nil, ErrPaymentMethodMismatch
		}
		endpoint.OverLimit = cents.GreaterThan(decimal.NewFromInt(endpoint.DailyLimitCents))
	}
	return byID, nil
}

// epayDailyReceipts returns the settled amount in cents for each requested service.
func epayDailyReceipts(tx *gorm.DB, ids []string, now time.Time) (map[string]decimal.Decimal, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	// Successful subscriptions already have a top-up mirror. Count it once,
	// across all credential versions, using the gateway amount in whole cents.
	// Older orders predate epay_money and only have money.
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var totals []struct {
		EndpointId string
		Cents      decimal.Decimal
	}
	if err := tx.Model(&TopUp{}).
		Select("v.endpoint_id, SUM(ROUND(COALESCE(CAST(NULLIF(top_ups.epay_money, '') AS DECIMAL(32,2)), top_ups.money) * 100)) AS cents").
		Joins("JOIN epay_endpoint_versions v ON v.id = top_ups.epay_version_id").
		Where("v.endpoint_id IN ? AND top_ups.payment_provider = ? AND top_ups.status = ?", ids, PaymentProviderEpay, common.TopUpStatusSuccess).
		Where("top_ups.complete_time >= ? AND top_ups.complete_time < ?", start.Unix(), start.AddDate(0, 0, 1).Unix()).
		Group("v.endpoint_id").Scan(&totals).Error; err != nil {
		return nil, err
	}
	receipts := make(map[string]decimal.Decimal, len(totals))
	for _, total := range totals {
		receipts[total.EndpointId] = total.Cents
	}
	return receipts, nil
}

type CheckoutPaymentMethods struct {
	Methods       []map[string]string
	EpayEnabled   bool
	HasDailyLimit bool
}

// AvailablePaymentMethods keeps the configured order and opaque selection IDs
// without exposing endpoint identifiers, limits or merchant configuration.
func AvailablePaymentMethods() (CheckoutPaymentMethods, error) {
	available := CheckoutPaymentMethods{Methods: []map[string]string{}}
	err := DB.Transaction(func(tx *gorm.DB) error {
		methods, err := epayPaymentMethods(tx)
		if err != nil {
			return err
		}
		var ids []string
		for _, method := range methods {
			if IsEpayPaymentMethod(method["type"]) {
				ids = append(ids, method["epay_endpoint_id"])
			}
		}
		endpoints, err := epayCheckoutEndpoints(tx, ids, time.Now())
		if err != nil {
			return err
		}
		for _, method := range methods {
			if method["type"] == "" {
				continue
			}
			mapi := false
			if IsEpayPaymentMethod(method["type"]) {
				endpoint := endpoints[method["epay_endpoint_id"]]
				if endpoint == nil {
					continue
				}
				if endpoint.DailyLimitCents > 0 {
					available.HasDailyLimit = true
				}
				if endpoint.OverLimit {
					continue
				}
				available.EpayEnabled = true
				mapi = endpoint.Mapi
			}
			method["id"] = EpayPaymentMethodKey(method)
			delete(method, "epay_endpoint_id")
			method["mapi"] = strconv.FormatBool(mapi)
			available.Methods = append(available.Methods, method)
		}
		return nil
	})
	return available, err
}

func ResolveEpayPaymentMethod(selection string) (*EpayEndpointVersion, error) {
	version, _, err := ResolveEpayPaymentSelection(selection)
	return version, err
}

// Legacy clients may submit a type only when it identifies exactly one configured method.
func ResolveEpayPaymentSelection(selection string) (*EpayEndpointVersion, string, error) {
	var version EpayEndpointVersion
	var selectedType string
	err := DB.Transaction(func(tx *gorm.DB) error {
		methods, err := epayPaymentMethods(tx)
		if err != nil {
			return err
		}
		var selected map[string]string
		for _, candidate := range methods {
			if IsEpayPaymentMethod(candidate["type"]) && EpayPaymentMethodKey(candidate) == selection {
				if selected != nil {
					return common.NewMessage("Please select a payment method")
				}
				selected = candidate
			}
		}
		if selected == nil {
			for _, candidate := range methods {
				if !IsEpayPaymentMethod(candidate["type"]) || candidate["type"] != selection {
					continue
				}
				if selected != nil {
					return common.NewMessage("Please select a payment method")
				}
				selected = candidate
			}
		}
		if selected == nil {
			return errors.New("支付方式不存在")
		}
		selectedType = selected["type"]
		id := selected["epay_endpoint_id"]
		endpoints, err := epayCheckoutEndpoints(tx, []string{id}, time.Now())
		if err != nil {
			return err
		}
		endpoint := endpoints[id]
		if endpoint == nil {
			return errors.New("支付服务不可用")
		}
		if endpoint.OverLimit {
			return ErrEpayDailyLimitExceeded
		}
		return tx.Where("id = ? AND endpoint_id = ?", endpoint.VersionId, endpoint.Id).First(&version).Error
	})
	return &version, selectedType, err
}

// EpayVerification carries verified order identity into the settlement transaction.
type EpayVerification struct {
	VersionId int
	Method    string
	Money     string
}

// validateEpaySettlement checks a verified gateway answer against the order:
// it must come from the order's endpoint version and pay its exact amount.
// paidMethod is the method the gateway reports, which may differ from the
// ordered one; it only has to match what the verified answer carried.
func validateEpaySettlement(versionId int, paidMethod string, money float64, payMoney string, verification []EpayVerification) error {
	if versionId <= 0 || len(verification) != 1 || verification[0].VersionId != versionId || verification[0].Method != paidMethod {
		return ErrPaymentMethodMismatch
	}
	expected := payMoney
	if expected == "" {
		expected = strconv.FormatFloat(money, 'f', 2, 64)
	}
	amount, err := decimal.NewFromString(verification[0].Money)
	if err != nil || amount.Sign() <= 0 {
		return errors.New("支付金额无效")
	}
	want, err := decimal.NewFromString(expected)
	if err != nil || !amount.Equal(want) {
		return errors.New("支付金额不匹配")
	}
	return nil
}

func GetEpayOrderVersion(tradeNo string, endpointId string, subscription bool) (*EpayEndpointVersion, error) {
	var versionId int
	var provider string
	var legacy bool
	if subscription {
		order := GetSubscriptionOrderByTradeNo(tradeNo)
		if order == nil {
			return nil, ErrSubscriptionOrderNotFound
		}
		versionId, provider, legacy = order.EpayVersionId, order.PaymentProvider, order.LegacyEpayCallback
	} else {
		order := GetTopUpByTradeNo(tradeNo)
		if order == nil {
			return nil, ErrTopUpNotFound
		}
		// A subscription mirror must never be handled as a wallet recharge.
		if GetSubscriptionOrderByTradeNo(tradeNo) != nil {
			return nil, ErrPaymentMethodMismatch
		}
		versionId, provider, legacy = order.EpayVersionId, order.PaymentProvider, order.LegacyEpayCallback
	}
	if provider != PaymentProviderEpay || versionId <= 0 || (endpointId == "" && !legacy) {
		return nil, ErrPaymentMethodMismatch
	}
	var version EpayEndpointVersion
	if err := DB.First(&version, versionId).Error; err != nil {
		return nil, err
	}
	if endpointId != "" && version.EndpointId != endpointId {
		return nil, ErrPaymentMethodMismatch
	}
	if endpointId == "" && version.EndpointId != "legacy" {
		return nil, ErrPaymentMethodMismatch
	}
	return &version, nil
}

func EpayCallbackPath(version *EpayEndpointVersion, subscription bool, action string) string {
	if subscription {
		return fmt.Sprintf("/api/subscription/epay/%s/%s", version.EndpointId, action)
	}
	return fmt.Sprintf("/api/user/epay/%s/%s", version.EndpointId, action)
}
