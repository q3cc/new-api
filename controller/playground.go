package controller

import (
	"errors"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

// clientDeviceTokenName is the token name logged for model calls a native
// client makes with its device login.
const clientDeviceTokenName = "lyrabox"

func Playground(c *gin.Context) {
	var newAPIError *types.NewAPIError

	defer func() {
		if newAPIError != nil {
			c.JSON(newAPIError.StatusCode, gin.H{
				"error": newAPIError.ToOpenAIError(common.UpstreamAddresses(c)...),
			})
		}
	}()

	useAccessToken := c.GetBool("use_access_token")
	if useAccessToken {
		newAPIError = types.NewError(errors.New(i18n.T(c, i18n.MsgRelayAccessTokenUnsupported)), types.ErrorCodeAccessDenied, types.ErrOptionWithSkipRetry())
		return
	}

	// Distribute already validated the request's group and recorded it.
	usingGroup := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	userId := c.GetInt("id")

	// Write user context to ensure acceptUnsetRatio is available
	userCache, err := model.GetUserCache(userId)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeQueryDataError, types.ErrOptionWithSkipRetry())
		return
	}
	userCache.WriteContext(c)

	// Native clients (Lyra Box) call models with their device login instead of
	// an API key; their usage is logged under the app's name.
	tokenName := fmt.Sprintf("playground-%s", usingGroup)
	if session, err := model.GetUserSessionCached(c.GetString("session_id")); err == nil && session.LoginMethod == service.ClientDeviceLoginMethod {
		tokenName = clientDeviceTokenName
	}
	tempToken := &model.Token{
		UserId: userId,
		Name:   tokenName,
		Group:  usingGroup,
	}
	_ = middleware.SetupContextForToken(c, tempToken)

	Relay(c, types.RelayFormatOpenAI)
}
