package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	apiResp "github.com/lejianwen/rustdesk-api/v2/http/response/api"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

type User struct {
}

// Info 用户信息
// @Tags 用户
// @Summary 获取当前账号资料
// @Description 仅 GET /user/info?overview=1 在 info 中返回 devices（可唯一定位的设备数）、entries（默认个人地址簿条目数）、tags（标签数）、password_set（是否已设本地密码）和 recent_logins（最近五条未删除的登录记录，含 created_at、platform、ip_location、client）。其他请求的 info 为空对象。
// @Produce json
// @Success 200 {object} apiResp.UserPayload
// @Failure 401,500 {object} response.ErrorResponse
// @Param overview query int false "GET 请求传 1 附加账号概览"
// @Router /user/info [get]
// @Security BearerAuth
func (u *User) Info(c *gin.Context) {
	if c.Query("overview") != "1" {
		u.CurrentUser(c)
		return
	}
	user := service.AllService.UserService.CurUser(c)
	info, err := service.AllService.UserService.AccountOverview(user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: response.TranslateMsg(c, "OperationFailed")})
		return
	}
	up := (&apiResp.UserPayload{}).FromCurrentUser(user)
	up.Info = info
	c.JSON(http.StatusOK, up)
}

// CurrentUser 返回当前账号资料。
// @Tags 用户
// @Summary 获取当前账号基本资料
// @Produce json
// @Success 200 {object} apiResp.UserPayload
// @Failure 401 {object} response.ErrorResponse
// @Router /currentUser [post]
// @Security BearerAuth
func (u *User) CurrentUser(c *gin.Context) {
	user := service.AllService.UserService.CurUser(c)
	c.JSON(http.StatusOK, (&apiResp.UserPayload{}).FromCurrentUser(user))
}

// UpdateProfile 修改当前账号昵称。
// @Tags 用户
// @Summary 修改当前账号昵称
// @Accept json
// @Produce json
// @Param body body admin.ProfileForm true "昵称去除首尾空白后须为 1 至 32 个字符"
// @Success 200 {object} apiResp.UserPayload
// @Failure 400,401,500 {object} response.ErrorResponse
// @Router /user/profile [put]
// @Security BearerAuth
func (u *User) UpdateProfile(c *gin.Context) {
	var form admin.ProfileForm
	if err := c.ShouldBindJSON(&form); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return
	}
	user := service.AllService.UserService.CurUser(c)
	user.Nickname = form.Nickname
	if err := service.AllService.UserService.Update(user, "nickname"); err != nil {
		if err == service.ErrInvalidNickname {
			response.Error(c, response.TranslateMsg(c, err.Error()))
		} else {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: response.TranslateMsg(c, "OperationFailed")})
		}
		return
	}
	u.CurrentUser(c)
}

// ChangePassword 修改当前账号的本地密码。
// @Tags 用户
// @Summary 修改当前账号密码
// @Description 已设置本地密码时必须验证旧密码。修改成功后撤销该账号所有会话，需重新登录。
// @Accept json
// @Produce json
// @Param body body admin.ChangeCurPasswordForm true "账号密码表单"
// @Success 200 {object} response.Response
// @Failure 400,401,500 {object} response.ErrorResponse
// @Router /user/change-password [post]
// @Security BearerAuth
func (u *User) ChangePassword(c *gin.Context) {
	var form admin.ChangeCurPasswordForm
	if err := c.ShouldBindJSON(&form); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if errs := global.Validator.ValidStruct(c, &form); len(errs) > 0 {
		response.Error(c, errs[0])
		return
	}
	user := service.AllService.UserService.CurUser(c)
	err := service.AllService.UserService.ChangeOwnPassword(user, form.OldPassword, form.NewPassword)
	switch err {
	case nil:
		response.Success(c, nil)
	case service.ErrOldPassword:
		response.Error(c, response.TranslateMsg(c, err.Error()))
	default:
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: response.TranslateMsg(c, "OperationFailed")})
	}
}
