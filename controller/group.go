package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
)

func GetGroups(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    ratio_setting.GetOrderedGroupNames(),
	})
}

func GetUserGroups(c *gin.Context) {
	usableGroups := make(map[string]map[string]any)
	userGroup := ""
	// /api/user/groups is public, so anonymous requests have no user id and use the public groups
	var userUsableGroups map[string]string
	if userId := c.GetInt("id"); userId > 0 {
		userGroup, _ = model.GetUserGroup(userId, false)
		userUsableGroups = service.GetUserUsableGroups(userGroup, userId)
	} else {
		userUsableGroups = service.GetUserUsableGroups(userGroup)
	}
	groupOrder := service.OrderUserUsableGroupNames(userUsableGroups)
	for _, groupName := range groupOrder {
		if groupName == "auto" {
			continue
		}
		// UserUsableGroups contains the groups that the user can use
		if desc, ok := userUsableGroups[groupName]; ok {
			usableGroups[groupName] = map[string]any{
				"ratio": service.GetUserGroupRatio(userGroup, groupName),
				"desc":  desc,
			}
		}
	}
	if _, ok := userUsableGroups["auto"]; ok {
		usableGroups["auto"] = map[string]any{
			"ratio": "auto",
			"desc":  setting.GetUsableGroupDescription("auto"),
		}
	}
	// "tag" is present only for groups an administrator tagged; the web console
	// detects the tag of the others from their name and description.
	for groupName, info := range usableGroups {
		if tag := ratio_setting.GetGroupTag(groupName); tag != "" {
			info["tag"] = tag
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success":     true,
		"message":     "",
		"data":        usableGroups,
		"group_order": groupOrder,
	})
}
