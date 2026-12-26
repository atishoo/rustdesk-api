package admin

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/controller/api"
	"github.com/lejianwen/rustdesk-api/v2/http/middleware"
	"github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	apiReq "github.com/lejianwen/rustdesk-api/v2/http/request/api"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	adResp "github.com/lejianwen/rustdesk-api/v2/http/response/admin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
)

type Login struct {
}

// Login 登录
// @Tags 登录
// @Summary 登录
// @Description 登录
// @Accept  json
// @Produce  json
// @Param body body admin.Login true "登录信息"
// @Success 200 {object} response.Response{data=adResp.LoginPayload}
// @Failure 500 {object} response.Response
// @Router /auth/login [post]
func (ct *Login) Login(c *gin.Context) {
	// 检查登录限制
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	_, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)

	f := &admin.Login{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), clientIp))
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), clientIp))
		response.Fail(c, 101, errList[0])
		return
	}

	// 检查是否需要验证码
	if needCaptcha {
		if f.CaptchaId == "" || f.Captcha == "" || !loginLimiter.VerifyCaptcha(f.CaptchaId, f.Captcha) {
			response.Fail(c, 110, response.TranslateMsg(c, "CaptchaError"))
			return
		}
	}

	u, password := service.AllService.UserService.InfoByEmailPassword(f.Email, f.Password)

	if u == nil {
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "EmailOrPasswordError", c.RemoteIP(), clientIp))
		loginLimiter.RecordFailedAttempt(clientIp)
		if _, needCaptcha = loginLimiter.CheckSecurityStatus(clientIp); needCaptcha {
			response.Fail(c, 110, response.TranslateMsg(c, "EmailOrPasswordError"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "EmailOrPasswordError"))
		}
		return
	}

	if !service.AllService.UserService.CheckUserEnable(u) {
		if needCaptcha {
			response.Fail(c, 110, response.TranslateMsg(c, "UserDisabled"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "UserDisabled"))
		return
	}

	ut, err := service.AllService.UserService.Login(u, &model.LoginLog{
		Client:   model.LoginLogClientWebAdmin,
		Uuid:     "", //must be empty
		Ip:       clientIp,
		Type:     model.LoginLogTypeAccount,
		Platform: f.Platform,
	}, false, password)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "SystemError"))
		return
	}

	// 登录成功，清除登录限制
	loginLimiter.RemoveAttempts(clientIp)
	responseLoginSuccess(c, u, ut.Token)
}

// @Tags 登录
// @Summary 获取登录验证码
// @Success 200 {object} response.Response
// @Router /auth/captcha [get]
func (ct *Login) Captcha(c *gin.Context) {
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	banned, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)
	if banned {
		response.Fail(c, 101, response.TranslateMsg(c, "LoginBanned"))
		return
	}
	if !needCaptcha {
		response.Fail(c, 101, response.TranslateMsg(c, "NoCaptchaRequired"))
		return
	}
	err, captcha := loginLimiter.RequireCaptcha()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "CaptchaError")+err.Error())
		return
	}
	err, b64 := loginLimiter.DrawCaptcha(captcha.Content)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "CaptchaError")+err.Error())
		return
	}
	response.Success(c, gin.H{
		"captcha": gin.H{
			"id":  captcha.Id,
			"b64": b64,
		},
	})
}

// Logout 登出
// @Tags 登录
// @Summary 登出
// @Description 登出
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /auth/logout [post]
// @Security token
func (ct *Login) Logout(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	token, ok := c.Get("token")
	if ok {
		if err := service.AllService.UserService.Logout(u, token.(string)); err != nil {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
			return
		}
	}
	response.Success(c, nil)
}

// LoginOptions
// @Tags 登录
// @Summary 登录选项
// @Description 登录选项
// @Accept  json
// @Produce  json
// @Param origin query string false "控制台来源"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.ErrorResponse
// @Router /auth/login-options [get]
func (ct *Login) LoginOptions(c *gin.Context) {
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	banned, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)
	if banned {
		response.Fail(c, 101, response.TranslateMsg(c, "LoginBanned"))
		return
	}
	origin := c.GetHeader("Origin")
	if origin == "" {
		origin = c.Query("origin")
	}
	ops := []string{}
	if middleware.AdminRedirectOriginAllowed(origin) {
		ops = append(ops, service.AllService.OauthService.GetOauthProviders()...)
	}
	response.Success(c, gin.H{
		"ops":          ops,
		"register":     service.RegistrationEnabled(),
		"need_captcha": needCaptcha,
	})
}

// OidcAuth
// @Tags Oauth
// @Summary OidcAuth
// @Description OidcAuth
// @Accept  json
// @Produce  json
// @Param body body apiReq.OidcAuthRequest true "授权请求和回跳地址"
// @Success 200 {object} response.Response
// @Router /auth/oauth/login [post]
func (ct *Login) OidcAuth(c *gin.Context) {
	f := &apiReq.OidcAuthRequest{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !middleware.AdminRedirectAllowed(f.RedirectURL, c.GetHeader("Origin")) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	err, state, verifier, nonce, url := service.AllService.OauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}
	if f.Op == model.OauthTypeWebauth {
		url = service.AdminPageURL(f.RedirectURL, "oauth/"+state)
	}
	ticket := ""
	if f.Op == model.OauthTypeWebauth {
		ticket = utils.RandomString(32)
		if ticket == "" {
			response.Error(c, response.TranslateMsg(c, "SystemError"))
			return
		}
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Op:         f.Op,
		Id:         string(f.Id),
		DeviceType: model.LoginLogClientWebAdmin,
		// DeviceOs: ct.Platform(c),
		DeviceName:  f.DeviceInfo.Name,
		DeviceOs:    f.DeviceInfo.Os,
		Uuid:        string(f.Uuid),
		Verifier:    verifier,
		Nonce:       nonce,
		RedirectURL: f.RedirectURL,
		Ticket:      ticket,
	}, 5*60)

	data := gin.H{
		"code": state,
		"url":  url,
	}
	if ticket != "" {
		data["ticket"] = ticket
	}
	response.Success(c, data)
}

// OidcAuthQuery
// @Tags Oauth
// @Summary OidcAuthQuery
// @Description OidcAuthQuery
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=adResp.LoginPayload}
// @Failure 500 {object} response.Response
// @Param body body apiReq.OidcAuthQuery true "授权状态和票据"
// @Router /auth/oauth/query [post]
func (ct *Login) OidcAuthQuery(c *gin.Context) {
	o := &api.Oauth{}
	u, ut := o.OidcAuthQueryPre(c, true)
	if ut == nil {
		return
	}
	responseLoginSuccess(c, u, ut.Token)
}

func responseLoginSuccess(c *gin.Context, u *model.User, token string) {
	lp := &adResp.LoginPayload{}
	lp.FromUser(u)
	lp.Token = token
	lp.RouteNames = service.AllService.UserService.RouteNames(u)
	response.Success(c, lp)
}
