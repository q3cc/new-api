package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupEpayCallbackTest(t *testing.T) (*model.EpayEndpointVersion, *model.EpayEndpointVersion) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	return setupEpayCallbackDatabase(t, db, common.DatabaseTypeSQLite)
}

func setupEpayCallbackDatabase(t *testing.T, db *gorm.DB, dialect common.DatabaseType) (*model.EpayEndpointVersion, *model.EpayEndpointVersion) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	priorRedis := common.RedisEnabled
	common.RedisEnabled = false
	prior, priorLog := model.DB, model.LOG_DB
	mainType, logType := common.MainDatabaseType(), common.LogDatabaseType()
	t.Setenv("LOG_SQL_DSN", "")
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(dialect, dialect)
	require.NoError(t, db.AutoMigrate(&model.Option{}, &model.EpayEndpoint{}, &model.EpayEndpointVersion{}, &model.TopUp{}, &model.SubscriptionOrder{}, &model.SubscriptionPlan{}, &model.User{}, &model.UserSubscription{}, &model.Log{}, &model.SystemTask{}))
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() {
		common.RedisEnabled = priorRedis
		model.DB, model.LOG_DB = prior, priorLog
		common.SetDatabaseTypes(mainType, logType)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	})
	a := &model.EpayEndpointVersion{EndpointId: "a", Address: "https://a.example.com", MerchantId: "101", SecretKey: "a-secret"}
	b := &model.EpayEndpointVersion{EndpointId: "b", Address: "https://b.example.com", MerchantId: "102", SecretKey: "b-secret"}
	require.NoError(t, db.Create(a).Error)
	require.NoError(t, db.Create(b).Error)
	require.NoError(t, db.Create(&model.User{Id: 900, Username: "callback_user", AffCode: "callback", Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&model.SubscriptionPlan{Id: 900, Title: "Callback Plan", PriceAmount: 9.99, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true}).Error)
	model.InvalidateSubscriptionPlanCache(900)
	return a, b
}

func TestEpayCallbacksRejectCrossEndpointAndTamperedPayments(t *testing.T) {
	a, b := setupEpayCallbackTest(t)
	gin.SetMode(gin.TestMode)
	oldQuota := common.QuotaPerUnit
	common.QuotaPerUnit = 500000
	t.Cleanup(func() { common.QuotaPerUnit = oldQuota })
	router := gin.New()
	router.GET("/wallet/:endpoint_id", EpayNotify)
	router.POST("/wallet/:endpoint_id", EpayNotify)
	router.GET("/wallet", EpayNotify)
	router.GET("/subscription/:endpoint_id", SubscriptionEpayNotify)
	router.GET("/return/:endpoint_id", SubscriptionEpayReturn)
	cases := []struct {
		name, kind, endpoint, pid, money, method string
		signer                                   *model.EpayEndpointVersion
		repeated                                 bool
	}{
		{name: "foreign endpoint signature", endpoint: "b", pid: "102", money: "10.00", method: "alipay", signer: b},
		{name: "foreign signature at correct endpoint", endpoint: "a", pid: "101", money: "10.00", method: "alipay", signer: b},
		{name: "merchant mismatch", endpoint: "a", pid: "102", money: "10.00", method: "alipay", signer: a},
		{name: "amount mismatch", endpoint: "a", pid: "101", money: "0.01", method: "alipay", signer: a},
		{name: "new order at legacy path", pid: "101", money: "10.00", method: "alipay", signer: a},
		{name: "duplicate signed parameter", endpoint: "a", pid: "101", money: "10.00", method: "alipay", signer: a, repeated: true},
		{name: "subscription foreign endpoint", kind: "subscription", endpoint: "b", pid: "102", money: "9.99", method: "alipay", signer: b},
		{name: "subscription browser return amount", kind: "return", endpoint: "a", pid: "101", money: "0.01", method: "alipay", signer: a},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			trade := "callback-" + strings.ReplaceAll(test.name, " ", "-")
			if test.kind == "" {
				require.NoError(t, (&model.TopUp{UserId: 900, Amount: 2, Money: 10, TradeNo: trade, PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "10.00", Status: common.TopUpStatusPending}).Insert())
			} else {
				require.NoError(t, (&model.SubscriptionOrder{UserId: 900, PlanId: 900, Money: 9.99, TradeNo: trade, PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "9.99", Status: common.TopUpStatusPending}).Insert())
			}
			params := epay.GenerateParams(map[string]string{"pid": test.pid, "out_trade_no": trade, "money": test.money, "type": test.method, "trade_status": epay.StatusTradeSuccess, "sign_type": "MD5"}, test.signer.SecretKey)
			values := url.Values{}
			for key, value := range params {
				values.Set(key, value)
			}
			if test.repeated {
				values.Add("money", "0.01")
			}
			path := "/wallet"
			if test.kind != "" {
				path = "/" + test.kind
			}
			if test.endpoint != "" {
				path += "/" + test.endpoint
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path+"?"+values.Encode(), nil))
			if test.kind == "return" {
				assert.Contains(t, recorder.Header().Get("Location"), "pay=fail")
			} else {
				assert.Equal(t, "fail", recorder.Body.String())
			}
			if test.kind == "" {
				assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(trade).Status)
			} else {
				assert.Equal(t, common.TopUpStatusPending, model.GetSubscriptionOrderByTradeNo(trade).Status)
			}
		})
	}
	var user model.User
	require.NoError(t, model.DB.First(&user, 900).Error)
	assert.Zero(t, user.Quota)
	var subscriptions int64
	require.NoError(t, model.DB.Model(&model.UserSubscription{}).Count(&subscriptions).Error)
	assert.Zero(t, subscriptions)

	// Correct callbacks remain valid after current configuration is absent.
	// The gateway may settle a WeChat order with Alipay: the verified payment
	// is credited and the order records the method actually paid.
	order := &model.TopUp{UserId: 900, Amount: 2, Money: 10, TradeNo: "callback-success", PaymentMethod: "wxpay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "10.00", Status: common.TopUpStatusPending}
	require.NoError(t, order.Insert())
	values := url.Values{}
	for key, value := range epay.GenerateParams(map[string]string{"pid": "101", "out_trade_no": order.TradeNo, "money": "10.00", "type": "alipay", "trade_status": epay.StatusTradeSuccess}, a.SecretKey) {
		values.Set(key, value)
	}
	for range 2 {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/wallet/a", strings.NewReader(values.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		router.ServeHTTP(recorder, request)
		assert.Equal(t, "success", recorder.Body.String())
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/wallet/b?"+values.Encode(), nil))
	assert.Equal(t, "fail", recorder.Body.String())
	require.NoError(t, model.DB.First(&user, 900).Error)
	assert.Equal(t, 1_000_000, user.Quota)
	assert.Equal(t, "alipay", model.GetTopUpByTradeNo(order.TradeNo).PaymentMethod)
	// Browser return and notify share the same verified, idempotent settlement.
	subOrder := &model.SubscriptionOrder{UserId: 900, PlanId: 900, Money: 9.99, TradeNo: "subscription-callback-success", PaymentMethod: "wxpay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "9.99", Status: common.TopUpStatusPending}
	require.NoError(t, subOrder.Insert())
	subValues := url.Values{}
	for key, value := range epay.GenerateParams(map[string]string{"pid": "101", "out_trade_no": subOrder.TradeNo, "money": "9.99", "type": "alipay", "trade_status": epay.StatusTradeSuccess}, a.SecretKey) {
		subValues.Set(key, value)
	}
	returned := httptest.NewRecorder()
	router.ServeHTTP(returned, httptest.NewRequest(http.MethodGet, "/return/a?"+subValues.Encode(), nil))
	assert.Contains(t, returned.Header().Get("Location"), "pay=success")
	for range 2 {
		notified := httptest.NewRecorder()
		router.ServeHTTP(notified, httptest.NewRequest(http.MethodGet, "/subscription/a?"+subValues.Encode(), nil))
		assert.Equal(t, "success", notified.Body.String())
	}
	require.NoError(t, model.DB.Model(&model.UserSubscription{}).Where("user_id = ?", 900).Count(&subscriptions).Error)
	assert.Equal(t, int64(1), subscriptions)
	assert.Equal(t, "alipay", model.GetSubscriptionOrderByTradeNo(subOrder.TradeNo).PaymentMethod)
	require.NoError(t, model.DB.First(&user, 900).Error)
	assert.Equal(t, 1_000_000, user.Quota)
	foreign := httptest.NewRecorder()
	router.ServeHTTP(foreign, httptest.NewRequest(http.MethodGet, "/subscription/b?"+subValues.Encode(), nil))
	assert.Equal(t, "fail", foreign.Body.String())
}

func TestEpaySubscriptionCreationPersistsHistoryAndServerSelectedService(t *testing.T) {
	a, b := setupEpayCallbackTest(t)
	confirmPaymentComplianceForTest(t)
	previousAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://api.example.com"
	t.Cleanup(func() { system_setting.ServerAddress = previousAddress })
	require.NoError(t, model.DB.Create(&model.EpayEndpoint{Id: "a", Name: "A", Enabled: true, VersionId: a.Id}).Error)
	require.NoError(t, model.DB.Create(&model.EpayEndpoint{Id: "b", Name: "B", Enabled: true, VersionId: b.Id}).Error)
	require.NoError(t, model.DB.Create(&model.Option{Key: "PayMethods", Value: `[{"name":"Alipay","type":"alipay","epay_endpoint_id":"a"},{"name":"WeChat","type":"wxpay","epay_endpoint_id":"b"}]`}).Error)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("id", 900); c.Next() })
	router.POST("/purchase", SubscriptionRequestEpay)
	router.GET("/history", GetUserTopUps)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/purchase", strings.NewReader(`{"plan_id":900,"payment_method":"alipay","epay_endpoint_id":"b"}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(response, request)
	var payment struct {
		Message string            `json:"message"`
		Data    map[string]string `json:"data"`
		URL     string            `json:"url"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payment))
	require.Equal(t, "success", payment.Message, response.Body.String())
	assert.Equal(t, "101", payment.Data["pid"])
	assert.Equal(t, "https://api.example.com/api/subscription/epay/a/notify", payment.Data["notify_url"])
	assert.Equal(t, "https://api.example.com/api/subscription/epay/a/return", payment.Data["return_url"])
	assert.Equal(t, "9.99", payment.Data["money"])
	assert.NotContains(t, response.Body.String(), a.SecretKey)
	order := model.GetSubscriptionOrderByTradeNo(payment.Data["out_trade_no"])
	require.NotNil(t, order)
	assert.Equal(t, a.Id, order.EpayVersionId)
	assert.Equal(t, common.TopUpStatusPending, order.Status)
	assert.Nil(t, model.GetTopUpByTradeNo(order.TradeNo), "no pending mirror is needed")
	// Independent requests represent refreshing and opening history after login.
	for range 2 {
		history := httptest.NewRecorder()
		router.ServeHTTP(history, httptest.NewRequest(http.MethodGet, "/history", nil))
		var data struct {
			Success bool `json:"success"`
			Data    struct {
				Total int                   `json:"total"`
				Items []model.BillingRecord `json:"items"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(history.Body.Bytes(), &data))
		require.True(t, data.Success, history.Body.String())
		require.Len(t, data.Data.Items, 1)
		assert.Equal(t, order.TradeNo, data.Data.Items[0].TradeNo)
		assert.Equal(t, "subscription", data.Data.Items[0].OrderType)
		assert.Equal(t, "Callback Plan", data.Data.Items[0].PlanTitle)
		assert.NotContains(t, history.Body.String(), "sign")
		assert.NotContains(t, history.Body.String(), a.SecretKey)
	}
	require.NoError(t, model.DB.Model(&model.EpayEndpoint{}).Where("id = ?", "a").Update("enabled", false).Error)
	rejected := httptest.NewRecorder()
	router.ServeHTTP(rejected, httptest.NewRequest(http.MethodPost, "/purchase", strings.NewReader(`{"plan_id":900,"payment_method":"alipay"}`)))
	assert.NotContains(t, rejected.Body.String(), `"message":"success"`)
	var count int64
	require.NoError(t, model.DB.Model(&model.SubscriptionOrder{}).Count(&count).Error)
	assert.Equal(t, int64(1), count, "disabled service cannot create another order")
}

func TestEpaySameTypeSelectionsAndOrderIsolation(t *testing.T) {
	a, b := setupEpayCallbackTest(t)
	oldOptions := common.OptionMap
	oldMethods := operation_setting.PayMethods2JsonString()
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = oldOptions
		require.NoError(t, operation_setting.UpdatePayMethodsByJsonString(oldMethods))
	})
	require.NoError(t, model.MigrateEpayEndpoints())
	confirmPaymentComplianceForTest(t)
	oldAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://api.example.com"
	t.Cleanup(func() { system_setting.ServerAddress = oldAddress })
	for _, version := range []*model.EpayEndpointVersion{a, b} {
		require.NoError(t, model.DB.Create(&model.EpayEndpoint{Id: version.EndpointId, Name: version.EndpointId, Enabled: true, VersionId: version.Id}).Error)
	}
	methods := []map[string]string{{"name": "Alipay B", "type": "alipay", "epay_endpoint_id": "b"}, {"name": "Alipay A", "type": "alipay", "epay_endpoint_id": "a"}}
	encoded, err := common.Marshal(methods)
	require.NoError(t, err)
	require.NoError(t, model.UpdateOption("PayMethods", string(encoded)))
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("id", 900); c.Next() })
	router.GET("/info", GetTopUpInfo)
	router.POST("/wallet", RequestEpay)
	router.POST("/subscription", SubscriptionRequestEpay)
	router.GET("/wallet/:endpoint_id", EpayNotify)
	router.GET("/subscription/:endpoint_id", SubscriptionEpayNotify)
	info := httptest.NewRecorder()
	router.ServeHTTP(info, httptest.NewRequest(http.MethodGet, "/info", nil))
	var listing struct {
		Data struct {
			Methods []map[string]string `json:"pay_methods"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(info.Body.Bytes(), &listing))
	require.GreaterOrEqual(t, len(listing.Data.Methods), 2)
	assert.Equal(t, "Alipay B", listing.Data.Methods[0]["name"])
	assert.NotEqual(t, listing.Data.Methods[0]["id"], listing.Data.Methods[1]["id"])
	for _, path := range []string{"/wallet", "/subscription"} {
		for _, version := range []*model.EpayEndpointVersion{a, b} {
			selection := model.EpayPaymentMethodKey(map[string]string{"type": "alipay", "epay_endpoint_id": version.EndpointId})
			body := fmt.Sprintf(`{"plan_id":900,"amount":2,"payment_method":%q,"epay_endpoint_id":"ignored"}`, selection)
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var payment struct {
				Message string            `json:"message"`
				Data    map[string]string `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payment))
			require.Equal(t, "success", payment.Message, response.Body.String())
			assert.Equal(t, "alipay", payment.Data["type"])
			assert.Equal(t, version.MerchantId, payment.Data["pid"])
			trade := payment.Data["out_trade_no"]
			if path == "/wallet" {
				order := model.GetTopUpByTradeNo(trade)
				require.NotNil(t, order)
				assert.Equal(t, version.Id, order.EpayVersionId)
				assert.Equal(t, "alipay", order.PaymentMethod)
			} else {
				order := model.GetSubscriptionOrderByTradeNo(trade)
				require.NotNil(t, order)
				assert.Equal(t, version.Id, order.EpayVersionId)
				assert.Equal(t, "alipay", order.PaymentMethod)
			}
			for _, signer := range []*model.EpayEndpointVersion{a, b, version} {
				params := epay.GenerateParams(map[string]string{"pid": signer.MerchantId, "out_trade_no": trade, "money": payment.Data["money"], "type": "alipay", "trade_status": epay.StatusTradeSuccess, "sign_type": "MD5"}, signer.SecretKey)
				values := url.Values{}
				for key, value := range params {
					values.Set(key, value)
				}
				callback := httptest.NewRecorder()
				router.ServeHTTP(callback, httptest.NewRequest(http.MethodGet, path+"/"+signer.EndpointId+"?"+values.Encode(), nil))
				if signer.EndpointId == version.EndpointId {
					assert.Equal(t, "success", callback.Body.String())
				} else {
					assert.Equal(t, "fail", callback.Body.String())
				}
			}
		}
	}
	for _, path := range []string{"/wallet", "/subscription"} {
		rejected := httptest.NewRecorder()
		router.ServeHTTP(rejected, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"amount":2,"plan_id":900,"payment_method":"alipay"}`)))
		assert.NotContains(t, rejected.Body.String(), `"message":"success"`)
	}
}

func TestEpayDailyLimitHidesAllServiceMethodsAndRejectsStaleOrders(t *testing.T) {
	a, _ := setupEpayCallbackTest(t)
	confirmPaymentComplianceForTest(t)
	oldAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://api.example.com"
	t.Cleanup(func() { system_setting.ServerAddress = oldAddress })
	require.NoError(t, model.DB.Create(&model.EpayEndpoint{
		Id: "a", Enabled: true, VersionId: a.Id, DailyLimitCents: 50_000,
	}).Error)
	require.NoError(t, model.DB.Create(&model.Option{Key: "PayMethods", Value: `[
		{"name":"Alipay","type":"alipay","epay_endpoint_id":"a"},
		{"name":"WeChat","type":"wxpay","epay_endpoint_id":"a"},
		{"name":"Stripe","type":"stripe"}
	]`}).Error)
	now := common.GetTimestamp()
	require.NoError(t, model.DB.Create(&[]model.TopUp{
		{TradeNo: "paid", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, Money: 500, EpayMoney: "500.00", Status: common.TopUpStatusSuccess, CompleteTime: now},
		{TradeNo: "failed", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, Money: 20, Status: common.TopUpStatusFailed, CompleteTime: now},
		{TradeNo: "pending", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, Money: 30, Status: common.TopUpStatusPending, CompleteTime: now},
	}).Error)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("id", 900); c.Next() })
	router.GET("/info", GetTopUpInfo)
	router.GET("/admin", GetEpayConfig)
	router.POST("/wallet", RequestEpay)
	router.POST("/subscription", SubscriptionRequestEpay)
	type listing struct {
		Data struct {
			Enabled       bool                `json:"enable_online_topup"`
			HasDailyLimit bool                `json:"epay_daily_limit_enabled"`
			Methods       []map[string]string `json:"pay_methods"`
		} `json:"data"`
	}
	getInfo := func() listing {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/info", nil))
		assert.NotContains(t, response.Body.String(), `"today_collected"`)
		var info listing
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &info))
		return info
	}
	info := getInfo()
	require.True(t, info.Data.Enabled)
	require.GreaterOrEqual(t, len(info.Data.Methods), 3)
	assert.Equal(t, "alipay", info.Data.Methods[0]["type"])
	assert.Equal(t, "wxpay", info.Data.Methods[1]["type"])
	assert.NotContains(t, info.Data.Methods[0], "epay_endpoint_id")
	assert.NotContains(t, info.Data.Methods[0], "daily_limit")
	selection := info.Data.Methods[0]["id"]
	require.NotEmpty(t, selection)
	create := func(path string) string {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"amount":600,"plan_id":900,"payment_method":%q}`, selection)))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(response, req)
		return response.Body.String()
	}
	// At exactly 500 the incoming amounts do not affect either purchase.
	assert.Contains(t, create("/wallet"), `"message":"success"`)
	assert.Contains(t, create("/subscription"), `"message":"success"`)
	require.NoError(t, model.DB.Create(&model.TopUp{
		TradeNo: "extra-cent", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id,
		Money: 0.01, EpayMoney: "0.01", Status: common.TopUpStatusSuccess, CompleteTime: now,
	}).Error)
	hidden := getInfo()
	assert.False(t, hidden.Data.Enabled)
	assert.True(t, hidden.Data.HasDailyLimit)
	require.NotEmpty(t, hidden.Data.Methods)
	assert.Equal(t, "stripe", hidden.Data.Methods[0]["type"])
	for _, method := range hidden.Data.Methods {
		assert.False(t, model.IsEpayPaymentMethod(method["type"]))
	}
	// The service stays in the admin list with its actual uncapped receipts.
	admin := httptest.NewRecorder()
	router.ServeHTTP(admin, httptest.NewRequest(http.MethodGet, "/admin", nil))
	var config struct {
		Data struct {
			TodayCollected map[string]float64         `json:"today_collected"`
			Endpoints      []model.EpayEndpointConfig `json:"endpoints"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(admin.Body.Bytes(), &config))
	require.Len(t, config.Data.Endpoints, 1)
	assert.Equal(t, 500.0, config.Data.Endpoints[0].DailyLimit)
	assert.Equal(t, 500.01, config.Data.TodayCollected["a"])
	assert.NotContains(t, admin.Body.String(), a.SecretKey)
	for _, path := range []string{"/wallet", "/subscription"} {
		assert.Contains(t, create(path), model.ErrEpayDailyLimitExceeded.Key)
	}
	var pending []model.SubscriptionOrder
	require.NoError(t, model.DB.Find(&pending).Error)
	require.Len(t, pending, 1)
	require.NoError(t, model.CompleteSubscriptionOrder(pending[0].TradeNo, "", model.PaymentProviderEpay, "alipay",
		model.EpayVerification{VersionId: a.Id, Method: "alipay", Money: "9.99"}))
	var walletOrders int64
	require.NoError(t, model.DB.Model(&model.TopUp{}).Where("user_id = ? AND status = ?", 900, common.TopUpStatusPending).Count(&walletOrders).Error)
	assert.EqualValues(t, 1, walletOrders)
}

func TestSubscriptionMapiReturnsCodeAndPollsOwnedOrder(t *testing.T) {
	service.InitHttpClient()
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skip("database DSN not configured")
			}
			db, _ := newAuditTestDatabase(t, dialect.kind, dsn)
			a, _ := setupEpayCallbackDatabase(t, db, common.DatabaseType(dialect.kind))
			confirmPaymentComplianceForTest(t)
			reject := false
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/mapi.php", r.URL.Path)
				require.NoError(t, r.ParseForm())
				assert.Contains(t, r.Form.Get("notify_url"), "/api/subscription/epay/a/notify")
				assert.Equal(t, "9.99", r.Form.Get("money"))
				if reject {
					_, _ = w.Write([]byte(`{"code":0,"msg":"declined"}`))
					return
				}
				_, _ = w.Write([]byte(`{"code":1,"qrcode":"https://pay.example/qr"}`))
			}))
			defer upstream.Close()
			require.NoError(t, model.DB.Model(a).Updates(map[string]any{"address": upstream.URL, "mapi": true}).Error)
			require.NoError(t, model.DB.Create(&model.EpayEndpoint{Id: "a", Name: "A", Enabled: true, VersionId: a.Id}).Error)
			require.NoError(t, model.DB.Create(&model.Option{Key: "PayMethods", Value: `[{"name":"Alipay","type":"alipay","epay_endpoint_id":"a"}]`}).Error)
			router := gin.New()
			userID := 900
			router.Use(func(c *gin.Context) { c.Set("id", userID); c.Next() })
			router.POST("/purchase", SubscriptionRequestEpay)
			router.GET("/status", GetTopUpStatus)
			router.GET("/notify/:endpoint_id", SubscriptionEpayNotify)
			response := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/purchase", strings.NewReader(`{"plan_id":900,"payment_method":"alipay"}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(response, req)
			var payment struct {
				Message string            `json:"message"`
				Data    map[string]string `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payment))
			require.Equal(t, "success", payment.Message, response.Body.String())
			require.Equal(t, "https://pay.example/qr", payment.Data["qrcode"])
			tradeNo := payment.Data["trade_no"]
			require.NotEmpty(t, tradeNo)
			for _, id := range []int{900, 901} {
				userID = id
				status := httptest.NewRecorder()
				router.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/status?trade_no="+tradeNo, nil))
				if id == 900 {
					assert.Contains(t, status.Body.String(), `"status":"pending"`)
				} else {
					assert.NotContains(t, status.Body.String(), tradeNo)
				}
			}

			userID = 900
			params := epay.GenerateParams(map[string]string{"pid": "101", "out_trade_no": tradeNo, "money": "9.99", "type": "alipay", "trade_status": epay.StatusTradeSuccess, "sign_type": "MD5"}, a.SecretKey)
			values := url.Values{}
			for key, value := range params {
				values.Set(key, value)
			}
			callback := httptest.NewRecorder()
			router.ServeHTTP(callback, httptest.NewRequest(http.MethodGet, "/notify/a?"+values.Encode(), nil))
			require.Equal(t, "success", callback.Body.String())
			settled := httptest.NewRecorder()
			router.ServeHTTP(settled, httptest.NewRequest(http.MethodGet, "/status?trade_no="+tradeNo, nil))
			assert.Contains(t, settled.Body.String(), `"status":"success"`)
			reject = true
			failed := httptest.NewRecorder()
			router.ServeHTTP(failed, httptest.NewRequest(http.MethodPost, "/purchase", strings.NewReader(`{"plan_id":900,"payment_method":"alipay"}`)))
			assert.NotContains(t, failed.Body.String(), `"message":"success"`)
			var failedOrder model.SubscriptionOrder
			require.NoError(t, model.DB.Where("trade_no <> ?", tradeNo).First(&failedOrder).Error)
			assert.Equal(t, common.TopUpStatusExpired, failedOrder.Status)

		})
	}
}

// An order whose gateway notification never arrived is settled when the owner
// asks the gateway about it. The billing history shows an unpaid epay order
// past its payment window as expired while a late payment still settles it.
func TestEpayActiveQuerySettlesOwnedOrders(t *testing.T) {
	service.InitHttpClient()
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skip("database DSN not configured")
			}
			db, _ := newAuditTestDatabase(t, dialect.kind, dsn)
			a, _ := setupEpayCallbackDatabase(t, db, common.DatabaseType(dialect.kind))
			paid := map[string]string{}
			queries := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queries++
				require.Equal(t, "/api.php", r.URL.Path)
				query := r.URL.Query()
				require.Equal(t, "order", query.Get("act"))
				require.Equal(t, "101", query.Get("pid"))
				require.Equal(t, a.SecretKey, query.Get("key"))
				tradeNo := query.Get("out_trade_no")
				money, ok := paid[tradeNo]
				status := 0
				if ok {
					status = 1
				}
				_, _ = fmt.Fprintf(w, `{"code":1,"pid":101,"out_trade_no":%q,"type":"alipay","money":%q,"status":%d}`, tradeNo, money, status)
			}))
			defer upstream.Close()
			require.NoError(t, model.DB.Model(a).Update("address", upstream.URL).Error)

			now := common.GetTimestamp()
			stale := now - model.EpayPaymentWindowSeconds - 60
			orders := []*model.TopUp{
				{UserId: 900, Amount: 10, Money: 7, TradeNo: "USR900NOfresh", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "7.00", CreateTime: now, Status: common.TopUpStatusPending},
				{UserId: 900, Amount: 10, Money: 7, TradeNo: "USR900NOlate", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "7.00", CreateTime: stale, Status: common.TopUpStatusPending},
				{UserId: 900, Amount: 10, Money: 7, TradeNo: "USR900NOshort", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "7.00", CreateTime: now, Status: common.TopUpStatusPending},
			}
			for _, order := range orders {
				require.NoError(t, model.DB.Create(order).Error)
			}
			require.NoError(t, model.DB.Create(&model.SubscriptionOrder{UserId: 900, PlanId: 900, Money: 9.99, TradeNo: "SUBUSR900NOplan", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "9.99", CreateTime: now, Status: common.TopUpStatusPending}).Error)

			userID := 900
			router := gin.New()
			router.Use(func(c *gin.Context) { c.Set("id", userID); c.Next() })
			router.POST("/query", QueryEpayOrder)
			var awaiting any
			ask := func(tradeNo string) (bool, string, string) {
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(`{"trade_no":"`+tradeNo+`"}`))
				req.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(recorder, req)
				var response struct {
					Success bool           `json:"success"`
					Message string         `json:"message"`
					Data    map[string]any `json:"data"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
				awaiting = response.Data["awaiting_payment"]
				status, _ := response.Data["status"].(string)
				return response.Success, status, response.Message
			}
			quota := func() int {
				var user model.User
				require.NoError(t, model.DB.First(&user, 900).Error)
				return user.Quota
			}

			ok, status, _ := ask("USR900NOfresh")
			require.True(t, ok)
			assert.Equal(t, common.TopUpStatusPending, status)
			ok, status, _ = ask("USR900NOlate")
			require.True(t, ok)
			assert.Equal(t, common.TopUpStatusExpired, status)
			assert.Equal(t, true, awaiting, "an unpaid order past its window still settles on a late payment")

			records, total, err := model.GetUserTopUps(900, &common.PageInfo{Page: 1, PageSize: 10})
			require.NoError(t, err)
			require.EqualValues(t, 4, total)
			shown := map[string]*model.BillingRecord{}
			for _, record := range records {
				shown[record.TradeNo] = record
			}
			assert.Equal(t, common.TopUpStatusExpired, shown["USR900NOlate"].Status)
			assert.True(t, shown["USR900NOlate"].AwaitingPayment)
			assert.Equal(t, common.TopUpStatusPending, shown["USR900NOfresh"].Status)
			admin, _, err := model.GetAdminBillingHistory("", model.BillingHistoryFilter{Status: common.TopUpStatusExpired}, &common.PageInfo{Page: 1, PageSize: 10})
			require.NoError(t, err)
			require.Len(t, admin, 1)
			assert.Equal(t, "USR900NOlate", admin[0].TradeNo)

			before := quota()
			paid["USR900NOlate"] = "7.00"
			ok, status, _ = ask("USR900NOlate")
			require.True(t, ok)
			assert.Equal(t, common.TopUpStatusSuccess, status)
			assert.Equal(t, false, awaiting)
			credited := quota()
			assert.Greater(t, credited, before)
			queriesBefore := queries
			ok, status, _ = ask("USR900NOlate")
			require.True(t, ok)
			assert.Equal(t, common.TopUpStatusSuccess, status)
			assert.Equal(t, credited, quota(), "a settled order is never credited twice")
			assert.Equal(t, queriesBefore, queries, "a settled order does not ask the gateway again")
			records, _, err = model.GetUserTopUps(900, &common.PageInfo{Page: 1, PageSize: 10})
			require.NoError(t, err)
			for _, record := range records {
				if record.TradeNo == "USR900NOlate" {
					assert.Equal(t, common.TopUpStatusSuccess, record.Status)
					assert.False(t, record.AwaitingPayment)
				}
			}

			paid["USR900NOshort"] = "0.01"
			ok, _, message := ask("USR900NOshort")
			assert.False(t, ok)
			assert.Equal(t, "The payment was found but could not be credited. Please contact support.", message)
			stored := model.GetTopUpByTradeNo("USR900NOshort")
			assert.Equal(t, common.TopUpStatusPending, stored.Status)
			assert.Equal(t, credited, quota())

			paid["SUBUSR900NOplan"] = "9.99"
			ok, status, _ = ask("SUBUSR900NOplan")
			require.True(t, ok)
			assert.Equal(t, common.TopUpStatusSuccess, status)
			var subscriptions int64
			require.NoError(t, model.DB.Model(&model.UserSubscription{}).Where("user_id = ?", 900).Count(&subscriptions).Error)
			assert.EqualValues(t, 1, subscriptions)

			// An administrator completes an order whatever its expiry, but not a
			// failed one.
			require.NoError(t, model.DB.Create(&model.TopUp{UserId: 900, Amount: 10, Money: 7, TradeNo: "USR900NOexpired", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "7.00", CreateTime: stale, Status: common.TopUpStatusExpired}).Error)
			require.NoError(t, model.DB.Create(&model.TopUp{UserId: 900, Amount: 10, Money: 7, TradeNo: "USR900NOfailed", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "7.00", CreateTime: now, Status: common.TopUpStatusFailed}).Error)
			require.NoError(t, model.DB.Create(&model.SubscriptionOrder{UserId: 900, PlanId: 900, Money: 9.99, TradeNo: "SUBUSR900NOexpired", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, EpayVersionId: a.Id, EpayMoney: "9.99", CreateTime: stale, Status: common.TopUpStatusPending}).Error)
			require.NoError(t, model.ExpireSubscriptionOrder("SUBUSR900NOexpired", model.PaymentProviderEpay))
			beforeAdmin := quota()
			require.NoError(t, model.ManualCompleteTopUp("USR900NOexpired", ""))
			assert.Greater(t, quota(), beforeAdmin)
			assert.Equal(t, common.TopUpStatusSuccess, model.GetTopUpByTradeNo("USR900NOexpired").Status)
			assert.Error(t, model.ManualCompleteTopUp("USR900NOfailed", ""))
			require.NoError(t, model.ManualCompleteTopUp("SUBUSR900NOexpired", ""))
			assert.Equal(t, common.TopUpStatusSuccess, model.GetSubscriptionOrderByTradeNo("SUBUSR900NOexpired").Status)
			require.NoError(t, model.DB.Model(&model.UserSubscription{}).Where("user_id = ?", 900).Count(&subscriptions).Error)
			assert.EqualValues(t, 2, subscriptions)

			userID = 901
			ok, _, message = ask("USR900NOfresh")
			assert.False(t, ok)
			assert.Equal(t, "Order not found", message)

			// The query URL carries the merchant key; a failed request must not
			// repeat it in the error that reaches the logs.
			upstream.Close()
			_, _, err = queryEpayOrder(t.Context(), &model.EpayEndpointVersion{Address: upstream.URL, MerchantId: "101", SecretKey: a.SecretKey}, "USR900NOfresh")
			require.Error(t, err)
			assert.NotContains(t, err.Error(), a.SecretKey)
		})
	}
}
