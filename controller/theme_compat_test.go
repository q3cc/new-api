package controller

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateOptionRejectsRetiredFrontendTheme(t *testing.T) {
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(
		http.MethodPut,
		"/api/option/",
		strings.NewReader(`{"key":"theme.frontend","value":"classic"}`),
	)

	UpdateOption(context)

	assert.Equal(t, http.StatusOK, response.Code)
	assert.JSONEq(t, `{"success":false,"message":"The Classic frontend has been removed. The theme can only be set to default","message_key":"The Classic frontend has been removed. The theme can only be set to default"}`, response.Body.String())
}

func TestGetStatusAdvertisesDefaultDashboard(t *testing.T) {
	previousMap := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() { common.OptionMap = previousMap })
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/status", nil)

	GetStatus(context)

	var payload struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	assert.True(t, payload.Success)
	assert.Equal(t, "default", payload.Data["theme"])
}

func setupFestiveThemeTest(t *testing.T) {
	t.Helper()
	setupEpayCallbackTest(t)
	previousMap := common.OptionMap
	setting := operation_setting.GetFestiveThemeSetting()
	previousSetting := *setting
	t.Cleanup(func() {
		common.OptionMap = previousMap
		*setting = previousSetting
	})
	// Reloading options also rebuilds the request policy; keep the current one.
	common.OptionMap = maps.Clone(model.CurrentRequestPolicy().Options)
}

func saveOption(t *testing.T, key string, value any) (success bool, message string) {
	t.Helper()
	body, err := common.Marshal(OptionUpdateRequest{Key: key, Value: value})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodPut, "/api/option/", strings.NewReader(string(body)))

	UpdateOption(context)

	var payload struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	return payload.Success, payload.Message
}

// festiveThemeStatus returns the festive_theme field of /api/status, or an
// empty string when the response has no such field.
func festiveThemeStatus(t *testing.T) string {
	t.Helper()
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/status", nil)

	GetStatus(context)

	var payload struct {
		Success bool                         `json:"success"`
		Data    map[string]common.RawMessage `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	return string(payload.Data["festive_theme"])
}

func TestFestiveThemeSavedAndShownInStatus(t *testing.T) {
	setupFestiveThemeTest(t)
	setting := operation_setting.GetFestiveThemeSetting()
	require.Equal(t, operation_setting.FestiveThemeSetting{Effects: true, Periods: operation_setting.FestiveThemePeriods{}}, *setting)

	const periods = `[{"theme":"new_year","start_time":300,"end_time":400},{"theme":"christmas","start_time":100,"end_time":299}]`
	const sortedPeriods = `[{"theme":"christmas","start_time":100,"end_time":299},{"theme":"new_year","start_time":300,"end_time":400}]`
	success, message := saveOption(t, "festive_theme_setting.periods", periods)
	require.True(t, success, message)
	assert.Empty(t, festiveThemeStatus(t), "a disabled theme must not be sent")

	success, message = saveOption(t, "festive_theme_setting.enabled", true)
	require.True(t, success, message)
	assert.JSONEq(t, `{"effects":true,"periods":`+sortedPeriods+`}`, festiveThemeStatus(t))

	success, message = saveOption(t, "festive_theme_setting.effects", false)
	require.True(t, success, message)
	want := `{"effects":false,"periods":` + sortedPeriods + `}`
	assert.JSONEq(t, want, festiveThemeStatus(t))

	*setting = operation_setting.FestiveThemeSetting{Effects: true}
	require.Empty(t, festiveThemeStatus(t))
	require.NoError(t, model.LoadOptionsFromDatabase())
	assert.JSONEq(t, want, festiveThemeStatus(t), "saved options must survive a restart")

	success, message = saveOption(t, "festive_theme_setting.periods", "[]")
	require.True(t, success, message)
	assert.Empty(t, festiveThemeStatus(t), "an enabled theme without periods must not be sent")
}

func TestFestiveThemeStatusSkipsInvalidStoredPeriods(t *testing.T) {
	const valid = `[{"theme":"christmas","start_time":100,"end_time":200},{"theme":"new_year","start_time":300,"end_time":400}]`
	tests := []struct {
		name   string
		stored string
		want   string
	}{
		{
			name:   "unusable entries",
			stored: `[{"theme":"easter","start_time":10,"end_time":20},{"theme":"christmas","start_time":0,"end_time":50},{"theme":"christmas","start_time":60,"end_time":60},{"theme":"new_year","start_time":300,"end_time":400}]`,
			want:   `[{"theme":"new_year","start_time":300,"end_time":400}]`,
		},
		{
			name:   "entries that do not decode",
			stored: `["christmas",null,{"theme":"christmas","start_time":"100","end_time":200},{"theme":"new_year","start_time":300,"end_time":400}]`,
			want:   `[{"theme":"new_year","start_time":300,"end_time":400}]`,
		},
		{
			name:   "missing fields do not come from the previous list",
			stored: `[{"theme":"christmas","start_time":100},{"start_time":300,"end_time":400}]`,
		},
		{
			name:   "repeated theme and overlap",
			stored: `[{"theme":"christmas","start_time":500,"end_time":600},{"theme":"new_year","start_time":200,"end_time":400},{"theme":"christmas","start_time":100,"end_time":200}]`,
			want:   `[{"theme":"christmas","start_time":100,"end_time":200}]`,
		},
		{name: "null", stored: `null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupFestiveThemeTest(t)
			require.NoError(t, model.DB.Create(&[]model.Option{
				{Key: "festive_theme_setting.enabled", Value: "true"},
				{Key: "festive_theme_setting.periods", Value: valid},
			}).Error)
			require.NoError(t, model.LoadOptionsFromDatabase())
			require.JSONEq(t, `{"effects":true,"periods":`+valid+`}`, festiveThemeStatus(t))

			require.NoError(t, model.DB.Save(&model.Option{Key: "festive_theme_setting.periods", Value: tc.stored}).Error)
			require.NoError(t, model.LoadOptionsFromDatabase())

			if tc.want == "" {
				assert.Empty(t, festiveThemeStatus(t))
				return
			}
			assert.JSONEq(t, `{"effects":true,"periods":`+tc.want+`}`, festiveThemeStatus(t))
		})
	}
}

func TestUpdateOptionRejectsInvalidFestiveThemePeriods(t *testing.T) {
	setupFestiveThemeTest(t)
	tests := []struct {
		name    string
		value   string
		message string
	}{
		{"malformed JSON", `[{"theme":"christmas"`, "Invalid parameters"},
		{"not a list", `{"theme":"christmas","start_time":100,"end_time":200}`, "Invalid parameters"},
		{"null", `null`, "Invalid parameters"},
		{"time is not a number", `[{"theme":"christmas","start_time":"100","end_time":200}]`, "Invalid parameters"},
		{"unknown theme", `[{"theme":"easter","start_time":100,"end_time":200}]`, "Invalid parameters"},
		{"start time is not positive", `[{"theme":"christmas","start_time":0,"end_time":200}]`, "Invalid parameters"},
		{"end time is not positive", `[{"theme":"christmas","start_time":100,"end_time":-1}]`, "Invalid parameters"},
		{"ends when it starts", `[{"theme":"christmas","start_time":100,"end_time":100}]`, "Each holiday theme period must end after it starts"},
		{"repeated theme", `[{"theme":"christmas","start_time":100,"end_time":200},{"theme":"christmas","start_time":300,"end_time":400}]`, "Each holiday theme can have only one period"},
		{"shares the boundary second", `[{"theme":"new_year","start_time":200,"end_time":300},{"theme":"christmas","start_time":100,"end_time":200}]`, "Holiday theme periods must not overlap"},
		{"contained period", `[{"theme":"christmas","start_time":100,"end_time":400},{"theme":"new_year","start_time":200,"end_time":300}]`, "Holiday theme periods must not overlap"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			success, message := saveOption(t, "festive_theme_setting.periods", tc.value)

			assert.False(t, success)
			assert.Equal(t, tc.message, message)
		})
	}

	var stored int64
	require.NoError(t, model.DB.Model(&model.Option{}).Where(&model.Option{Key: "festive_theme_setting.periods"}).Count(&stored).Error)
	assert.Zero(t, stored, "rejected periods must not be stored")
}
