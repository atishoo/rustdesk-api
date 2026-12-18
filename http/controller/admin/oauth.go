package admin

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/middleware"
	"github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	adminReq "github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"gorm.io/gorm"
)

type Oauth struct {
}

// Info
// @Tags Oauth
// @Summary 查询授权请求
// @Param code query string true "授权码"
// @Success 200 {object} response.Response
// @Router /auth/oauth/info [get]
// @Security token
func (o *Oauth) Info(c *gin.Context) {
	code := c.Query("code")
	if code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	v := service.AllService.OauthService.GetOauthCache(code)
	if v == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	response.Success(c, v)
}

// @Tags Oauth
// @Summary 发起第三方账号绑定
// @Accept json
// @Param body body admin.BindOauthForm true "发起第三方账号绑定"
// @Success 200 {object} response.Response
// @Router /auth/oauth/bind [post]
// @Security token
func (o *Oauth) ToBind(c *gin.Context) {
	f := &adminReq.BindOauthForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !middleware.AdminRedirectAllowed(f.RedirectURL, c.GetHeader("Origin")) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := service.AllService.UserService.CurUser(c)

	utr := service.AllService.UserService.UserThirdInfo(u.Id, f.Op)
	if utr.Id > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthHasBindOtherUser"))
		return
	}

	err, state, verifier, nonce, url := service.AllService.OauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:      service.OauthActionTypeBind,
		Op:          f.Op,
		UserId:      u.Id,
		Verifier:    verifier,
		Nonce:       nonce,
		RedirectURL: f.RedirectURL,
	}, 5*60)

	response.Success(c, gin.H{
		"code": state,
		"url":  url,
	})
}

// Confirm 确认授权登录
// @Tags Oauth
// @Summary 确认授权登录
// @Accept json
// @Param body body admin.OauthConfirmForm true "确认授权登录"
// @Success 200 {object} response.Response
// @Router /auth/oauth/confirm [post]
// @Security token
func (o *Oauth) Confirm(c *gin.Context) {
	j := &adminReq.OauthConfirmForm{}
	err := c.ShouldBindJSON(j)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if j.Code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	v := service.AllService.OauthService.GetOauthCache(j.Code)
	if v == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	if v.Action != service.OauthActionTypeLogin || v.Op != model.OauthTypeWebauth || v.UserId != 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	v = service.AllService.OauthService.ConfirmWebauth(j.Code, u.Id)
	if v == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	response.Success(c, v)
}

// @Tags Oauth
// @Summary 确认第三方账号绑定
// @Accept json
// @Param body body admin.OauthConfirmForm true "确认第三方账号绑定"
// @Success 200 {object} response.Response
// @Router /auth/oauth/bind-confirm [post]
// @Security token
func (o *Oauth) BindConfirm(c *gin.Context) {
	j := &adminReq.OauthConfirmForm{}
	err := c.ShouldBindJSON(j)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if j.Code == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	oauthService := service.AllService.OauthService
	oauthCache := oauthService.GetOauthCache(j.Code)
	if oauthCache == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	if oauthCache.Action != service.OauthActionTypeLogin || oauthCache.UserId != 0 || oauthCache.OpenId == "" || oauthCache.Binding {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	ticket := ""
	if oauthCache.DeviceType == model.LoginLogClientWebAdmin {
		ticket = utils.RandomString(32)
		if ticket == "" {
			response.Error(c, response.TranslateMsg(c, "SystemError"))
			return
		}
	}
	claimed := *oauthCache
	claimed.Binding = true
	if !oauthService.ReplaceOauthCache(j.Code, oauthCache, &claimed) {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
		return
	}
	oauthUser := oauthCache.ToOauthUser()
	user := service.AllService.UserService.CurUser(c)
	err = oauthService.BindOauthUser(user.Id, oauthUser, oauthCache.Op, oauthCache.ProviderIdentity)
	if err != nil {
		if errors.Is(err, service.ErrOauthIdentityChanged) {
			oauthService.DeleteOauthCache(j.Code)
			response.Fail(c, 101, response.TranslateMsg(c, "OauthExpired"))
			return
		}
		oauthService.ReplaceOauthCache(j.Code, &claimed, oauthCache)
		response.Fail(c, 101, response.TranslateMsg(c, "BindFail"))
		return
	}

	confirmed := *oauthCache
	confirmed.UserId = user.Id
	confirmed.Ticket = ticket
	if !oauthService.ReplaceOauthCache(j.Code, &claimed, &confirmed) {
		response.Success(c, gin.H{"ticket": "", "reauth_required": true})
		return
	}
	response.Success(c, gin.H{"ticket": ticket})
}

// @Tags Oauth
// @Summary 解绑第三方账号
// @Accept json
// @Param body body admin.UnBindOauthForm true "解绑第三方账号"
// @Success 200 {object} response.Response
// @Router /auth/oauth/unbind [post]
// @Security token
func (o *Oauth) Unbind(c *gin.Context) {
	f := &adminReq.UnBindOauthForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	loginBanned, _ := global.LoginLimiter.CheckSecurityStatus(c.ClientIP())
	err = service.AllService.OauthService.UnBindOauthUser(u.Id, f.Op, f.LdapPassword, loginBanned)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, service.ErrLastLoginMethod):
		response.Fail(c, 101, response.TranslateMsg(c, "LastLoginMethod"))
	case errors.Is(err, service.ErrLdapUnbindPasswordRequired):
		response.Fail(c, 111, response.TranslateMsg(c, "LdapUnbindPasswordRequired"))
	case errors.Is(err, service.ErrLdapUnbindVerificationFailed):
		response.Fail(c, 112, response.TranslateMsg(c, "LdapUnbindVerificationFailed"))
	case errors.Is(err, service.ErrLdapUnbindRateLimited):
		response.Fail(c, http.StatusLocked, response.TranslateMsg(c, "LdapUnbindRateLimited"))
	case err != nil:
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
	default:
		response.Success(c, nil)
	}
}

// Detail Oauth
// @Tags Oauth
// @Summary Oauth详情
// @Description Oauth详情
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.Oauth}
// @Failure 500 {object} response.Response
// @Router /auth/oauth/providers/{id} [get]
// @Security token
func (o *Oauth) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.OauthService.InfoById(uint(iid))
	if u.Id > 0 {
		u.CredentialRevision = u.CredentialsRevision()
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// Create 创建Oauth
// @Tags Oauth
// @Summary 创建Oauth
// @Description 创建Oauth
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth信息"
// @Success 200 {object} response.Response{data=model.Oauth}
// @Failure 500 {object} response.Response
// @Router /auth/oauth/providers [post]
// @Security token
func (o *Oauth) Create(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToOauth()
	err := u.FormatOauthInfo()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	ex := service.AllService.OauthService.InfoByOp(u.Op)
	if ex.Id > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
		return
	}
	err = service.AllService.OauthService.Create(u)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// List 列表
// @Tags Oauth
// @Summary Oauth列表
// @Description Oauth列表
// @Accept  json
// @Produce  json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Success 200 {object} response.Response{data=model.OauthList}
// @Failure 500 {object} response.Response
// @Router /auth/oauth/providers [get]
// @Security token
func (o *Oauth) List(c *gin.Context) {
	query := &admin.PageQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res := service.AllService.OauthService.List(query.Page, query.PageSize, nil)
	res.RedirectURL = service.OauthRedirectURL()
	for _, provider := range res.Oauths {
		provider.CredentialRevision = provider.CredentialsRevision()
	}
	response.Success(c, res)
}

// Update 编辑
// @Tags Oauth
// @Summary Oauth编辑
// @Description Oauth编辑
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth信息"
// @Success 200 {object} response.Response{data=model.OauthList}
// @Failure 500 {object} response.Response
// @Router /auth/oauth/providers/update [post]
// @Security token
func (o *Oauth) Update(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	err := service.AllService.OauthService.Update(f.Id, f.CredentialRevision, f.Apply)
	if errors.Is(err, service.ErrOauthCredentialsChanged) {
		response.Fail(c, http.StatusConflict, response.TranslateMsg(c, "OauthCredentialsChanged"))
		return
	}
	if errors.Is(err, service.ErrOauthIdentityBound) {
		response.Fail(c, 101, response.TranslateMsg(c, "OauthIdentityBound"))
		return
	}
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete 删除
// @Tags Oauth
// @Summary Oauth删除
// @Description Oauth删除
// @Accept  json
// @Produce  json
// @Param body body admin.OauthForm true "Oauth信息"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /auth/oauth/providers/delete [post]
// @Security token
func (o *Oauth) Delete(c *gin.Context) {
	f := &admin.OauthForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.OauthService.InfoById(f.Id)
	if u.Id > 0 {
		err := service.AllService.OauthService.Delete(u)
		if err == nil {
			response.Success(c, nil)
			return
		}
		if errors.Is(err, service.ErrOauthIdentityBound) {
			response.Fail(c, 101, response.TranslateMsg(c, "OauthIdentityBound"))
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}
