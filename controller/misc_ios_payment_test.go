package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIOSPaymentCloudControlExposedInStatusAndTopUpInfo(t *testing.T) {
	setupEpayCallbackTest(t)
	require.NoError(t, model.MigrateEpayEndpoints())
	paymentSetting := operation_setting.GetPaymentSetting()
	originalEnabled := paymentSetting.IOSPaymentEnabled
	originalOptionMap := common.OptionMap
	t.Cleanup(func() {
		paymentSetting.IOSPaymentEnabled = originalEnabled
		common.OptionMap = originalOptionMap
	})
	common.OptionMap = map[string]string{}

	assert.False(t, originalEnabled, "ios_payment_enabled should default to false")

	for _, want := range []bool{false, true} {
		paymentSetting.IOSPaymentEnabled = want

		t.Run("GetStatus", func(t *testing.T) {
			response := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(response)
			context.Request = httptest.NewRequest(http.MethodGet, "/api/status", nil)

			GetStatus(context)

			var payload struct {
				Success bool           `json:"success"`
				Data    map[string]any `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
			require.True(t, payload.Success)
			assert.Equal(t, want, payload.Data["ios_payment_enabled"])
		})

		t.Run("GetTopUpInfo", func(t *testing.T) {
			response := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(response)
			context.Request = httptest.NewRequest(http.MethodGet, "/api/user/topup/info", nil)

			GetTopUpInfo(context)

			var payload struct {
				Success bool           `json:"success"`
				Data    map[string]any `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
			require.True(t, payload.Success)
			assert.Equal(t, want, payload.Data["ios_payment_enabled"])
		})
	}
}
