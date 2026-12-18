package admin

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	adResp "github.com/lejianwen/rustdesk-api/v2/http/response/admin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"gorm.io/gorm"
	"strconv"
)

type User struct {
}

// Detail 管理员
// @Tags 用户
// @Summary 管理员详情
// @Description 管理员详情
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /users/{id} [get]
// @Security token
func (ct *User) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.UserService.InfoById(uint(iid))
	if u.Id > 0 {
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// Create 管理员
// @Tags 用户
// @Summary 创建管理员
// @Description 创建管理员
// @Accept  json
// @Produce  json
// @Param body body admin.UserForm true "管理员信息"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /users [post]
// @Security token
func (ct *User) Create(c *gin.Context) {
	f := &admin.UserForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	f.Nickname = strings.TrimSpace(f.Nickname)
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToUser()
	err := service.AllService.UserService.Create(u)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// List 列表
// @Tags 用户
// @Summary 管理员列表
// @Description 管理员列表
// @Accept  json
// @Produce  json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Param email query string false "邮箱"
// @Param nickname query string false "昵称"
// @Success 200 {object} response.Response{data=model.UserList}
// @Failure 500 {object} response.Response
// @Router /users [get]
// @Security token
func (ct *User) List(c *gin.Context) {
	query := &admin.UserQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := service.RecoverExpiredLLMPoints(c.Request.Context(), 0); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res := service.AllService.UserService.List(query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.Email != "" {
			tx.Where("email like ?", "%"+query.Email+"%")
		}
		if query.Nickname != "" {
			tx.Where("nickname like ?", "%"+query.Nickname+"%")
		}
	})
	response.Success(c, res)
}

// Update 编辑
// @Tags 用户
// @Summary 管理员编辑
// @Description 管理员编辑
// @Accept  json
// @Produce  json
// @Param body body admin.UserForm true "用户信息"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /users/update [post]
// @Security token
func (ct *User) Update(c *gin.Context) {
	f := &admin.UserForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	f.Nickname = strings.TrimSpace(f.Nickname)
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToUser()
	fields := []string{"email", "nickname", "status"}
	if f.IsAdmin != nil {
		fields = append(fields, "is_admin")
	}
	for field, value := range map[string]*string{"remark": f.Remark} {
		if value != nil {
			fields = append(fields, field)
		}
	}
	err := service.AllService.UserService.Update(u, fields...)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+userChangeErrorMessage(c, err))
		return
	}
	response.Success(c, nil)
}

// UpdateStatus 启用或停用用户
// @Tags 用户
// @Summary 启用或停用用户
// @Accept json
// @Produce json
// @Param body body admin.UserStatusForm true "用户状态"
// @Success 200 {object} response.Response
// @Router /users/update-status [post]
// @Security token
func (ct *User) UpdateStatus(c *gin.Context) {
	f := &admin.UserStatusForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if errors := global.Validator.ValidStruct(c, f); len(errors) > 0 {
		response.Fail(c, 101, errors[0])
		return
	}
	u := &model.User{IdModel: model.IdModel{Id: f.Id}, Status: f.Status}
	if err := service.AllService.UserService.Update(u, "status"); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+userChangeErrorMessage(c, err))
		return
	}
	response.Success(c, nil)
}

// @Tags 用户
// @Summary 调整账号积分
// @Accept json
// @Param body body admin.UserPointsForm true "调整账号积分"
// @Success 200 {object} response.Response
// @Router /users/adjust-points [post]
// @Security token
func (ct *User) AdjustPoints(c *gin.Context) {
	var form admin.UserPointsForm
	if err := c.ShouldBindJSON(&form); err != nil {
		response.Fail(c, 101, "请输入有效的用户和积分调整值")
		return
	}
	if err := service.AllService.UserService.AdjustPoints(c.Request.Context(), form.Id, form.Delta); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete 删除
// @Tags 用户
// @Summary 管理员删除
// @Description 管理员编删除
// @Accept  json
// @Produce  json
// @Param body body admin.UserForm true "用户信息"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /users/delete [post]
// @Security token
func (ct *User) Delete(c *gin.Context) {
	f := &admin.UserForm{}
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
	u := service.AllService.UserService.InfoById(f.Id)
	if u.Id > 0 {
		err := service.AllService.UserService.Delete(u)
		if err == nil {
			response.Success(c, nil)
			return
		}
		response.Fail(c, 101, userChangeErrorMessage(c, err))
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}

func userChangeErrorMessage(c *gin.Context, err error) string {
	switch err {
	case service.ErrLdapLastLocalAdmin, service.ErrLdapDirectoryUnavailable, service.ErrLdapSettingsChanged, service.ErrLdapSettingsTableMissing:
		return response.TranslateMsg(c, err.Error())
	default:
		return err.Error()
	}
}

// UpdatePassword 修改密码
// @Tags 用户
// @Summary 修改密码
// @Description 修改密码
// @Accept  json
// @Produce  json
// @Param body body admin.UserPasswordForm true "用户信息"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /users/change-password [post]
// @Security token
func (ct *User) UpdatePassword(c *gin.Context) {
	f := &admin.UserPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.InfoById(f.Id)
	if u.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err := service.AllService.UserService.UpdatePassword(u, f.Password)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Current 当前用户
// @Tags 用户
// @Summary 当前用户
// @Description 当前用户
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=adResp.LoginPayload}
// @Failure 500 {object} response.Response
// @Router /users/me [get]
// @Security token
func (ct *User) Current(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	token, _ := c.Get("token")
	t := token.(string)
	responseLoginSuccess(c, u, t)
}

// ChangeCurPwd 修改当前用户密码
// @Tags 用户
// @Summary 修改当前用户密码
// @Description 修改当前用户密码
// @Accept  json
// @Produce  json
// @Param body body admin.ChangeCurPasswordForm true "用户信息"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /auth/change-password [post]
// @Security token
func (ct *User) ChangeCurPwd(c *gin.Context) {
	f := &admin.ChangeCurPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.CurUser(c)
	// Verify the old password only when the account already has one set
	if !service.AllService.UserService.IsPasswordEmptyByUser(u) {
		ok, _, err := utils.VerifyPassword(u.Password, f.OldPassword)
		if err != nil || !ok {
			response.Fail(c, 101, response.TranslateMsg(c, "OldPasswordError"))
			return
		}
	}
	err := service.AllService.UserService.UpdatePassword(u, f.NewPassword)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// MyOauth
// @Tags 用户
// @Summary 我的授权
// @Description 我的授权
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=[]adResp.UserOauthItem}
// @Failure 500 {object} response.Response
// @Router /auth/oauth/bindings [get]
// @Security token
func (ct *User) MyOauth(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	oal := service.AllService.OauthService.List(1, 100, nil)
	ops := make([]string, 0)
	for _, oa := range oal.Oauths {
		ops = append(ops, oa.Op)
	}
	uts := service.AllService.UserService.UserThirdsByUserId(u.Id)
	res := make([]*adResp.UserOauthItem, 0)
	for _, oa := range oal.Oauths {
		item := &adResp.UserOauthItem{
			Op: oa.Op,
		}
		for _, ut := range uts {
			if ut.Op == oa.Op {
				item.Status = 1
				break
			}
		}
		res = append(res, item)
	}
	response.Success(c, res)
}

// EmailCode sends a one-time verification code for registration or password reset.
// @Tags 登录
// @Summary 发送邮箱验证码
// @Accept json
// @Param body body admin.EmailCodeForm true "发送邮箱验证码"
// @Success 200 {object} response.Response
// @Router /auth/email-code [post]
func (ct *User) EmailCode(c *gin.Context) {
	f := &admin.EmailCodeForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if errList := global.Validator.ValidStruct(c, f); len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.SendEmailCode(f.Email, f.Purpose); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, err.Error()))
		return
	}
	response.Success(c, nil)
}

// Register
// @Tags 登录
// @Summary 注册账号
// @Accept json
// @Param body body admin.RegisterForm true "注册账号"
// @Success 200 {object} response.Response
// @Router /auth/register [post]
func (ct *User) Register(c *gin.Context) {
	enabled, err := service.RegistrationState()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if !enabled {
		response.Fail(c, 101, response.TranslateMsg(c, "RegisterClosed"))
		return
	}
	f := &admin.RegisterForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	if f.Password != f.ConfirmPassword {
		response.Fail(c, 101, response.TranslateMsg(c, "PasswordNotMatch"))
		return
	}
	u, err := service.AllService.UserService.RegisterByEmail(f.Email, f.Password, f.Code)
	if err != nil || u == nil || u.Id == 0 {
		if err != nil {
			response.Fail(c, 101, response.TranslateMsg(c, err.Error()))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
		}
		return
	}
	// 注册成功后自动登录
	ut, err := service.AllService.UserService.Login(u, &model.LoginLog{
		UserId: u.Id,
		Client: model.LoginLogClientWebAdmin,
		Uuid:   "",
		Ip:     c.ClientIP(),
		Type:   model.LoginLogTypeAccount,
	}, false, nil)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "SystemError"))
		return
	}
	responseLoginSuccess(c, u, ut.Token)
}

// ResetPassword resets a local account password after email verification.
// @Tags 登录
// @Summary 通过邮箱验证码重置密码
// @Accept json
// @Param body body admin.ResetPasswordForm true "通过邮箱验证码重置密码"
// @Success 200 {object} response.Response
// @Router /auth/reset-password [post]
func (ct *User) ResetPassword(c *gin.Context) {
	f := &admin.ResetPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if errList := global.Validator.ValidStruct(c, f); len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	f.Email = strings.ToLower(strings.TrimSpace(f.Email))
	if f.Password != f.ConfirmPassword {
		response.Fail(c, 101, response.TranslateMsg(c, "PasswordNotMatch"))
		return
	}
	if err := service.AllService.UserService.ResetPasswordByEmail(f.Email, f.Password, f.Code); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, err.Error()))
		return
	}
	response.Success(c, nil)
}
