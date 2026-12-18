package router

import (
	"github.com/gin-gonic/gin"
	_ "github.com/lejianwen/rustdesk-api/v2/docs/admin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/controller/admin"
	"github.com/lejianwen/rustdesk-api/v2/http/controller/admin/my"
	"github.com/lejianwen/rustdesk-api/v2/http/middleware"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

func Init(g *gin.Engine) {
	if global.Config.App.ShowSwagger == 1 {
		g.GET("/docs/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.InstanceName("admin")))
	}

	users := &admin.User{}
	g.GET("/api/avatar/:name", users.Avatar)

	login := &admin.Login{}
	limitLogin := middleware.Limiter()
	auth := g.Group("/auth")
	auth.POST("/login", limitLogin, login.Login)
	auth.GET("/captcha", limitLogin, login.Captcha)
	auth.GET("/login-options", limitLogin, login.LoginOptions)
	auth.POST("/email-code", users.EmailCode)
	auth.POST("/register", users.Register)
	auth.POST("/reset-password", users.ResetPassword)
	auth.POST("/oauth/login", login.OidcAuth)
	auth.POST("/oauth/query", login.OidcAuthQuery)

	account := g.Group("", middleware.BackendUserAuth())
	account.POST("/auth/logout", login.Logout)
	account.POST("/auth/change-password", users.ChangeCurPwd)
	account.GET("/users/me", users.Current)
	account.PUT("/users/me", users.UpdateProfile)
	account.POST("/users/me/avatar", users.UploadAvatar)

	oauth := &admin.Oauth{}
	account.GET("/auth/oauth/bindings", users.MyOauth)
	account.GET("/auth/oauth/info", oauth.Info)
	account.POST("/auth/oauth/confirm", oauth.Confirm)
	account.POST("/auth/oauth/bind", oauth.ToBind)
	account.POST("/auth/oauth/bind-confirm", oauth.BindConfirm)
	account.POST("/auth/oauth/unbind", oauth.Unbind)

	config := &admin.Config{}
	account.GET("/config/server", config.ServerConfig)
	account.GET("/config/app", config.AppConfig)

	devices := &admin.Peer{}
	account.POST("/devices/simple-data", devices.SimpleData)
	bindPersonal(account.Group("/me"))

	privileged := account.Group("", middleware.AdminPrivilege())
	privileged.GET("/users", users.List)
	privileged.GET("/users/:id", users.Detail)
	privileged.POST("/users", users.Create)
	privileged.POST("/users/update", users.Update)
	privileged.POST("/users/update-status", users.UpdateStatus)
	privileged.POST("/users/adjust-points", users.AdjustPoints)
	privileged.POST("/users/delete", users.Delete)
	privileged.POST("/users/change-password", users.UpdatePassword)

	privileged.GET("/devices", devices.List)
	privileged.GET("/devices/:id", devices.Detail)
	privileged.POST("/devices/update", devices.Update)
	privileged.POST("/devices/delete", devices.Delete)
	privileged.POST("/devices/batch-delete", devices.BatchDelete)

	providers := privileged.Group("/auth/oauth/providers")
	providers.GET("", oauth.List)
	providers.GET("/:id", oauth.Detail)
	providers.POST("", oauth.Create)
	providers.POST("/update", oauth.Update)
	providers.POST("/delete", oauth.Delete)

	settings := privileged.Group("/config")
	settings.POST("/app", config.UpdateAppConfig)
	settings.GET("/ldap", config.LdapConfig)
	settings.POST("/ldap", config.UpdateLdapConfig)
	settings.GET("/llm", config.LLMConfig)
	settings.POST("/llm", config.UpdateLLMConfig)
	settings.POST("/llm/test", config.TestLLMConfig)
	settings.POST("/llm/discover", config.DiscoverLLMModels)
	settings.POST("/llm/delete", config.DeleteLLMConfig)

	bindDirectory(privileged)
	bindRecords(privileged)

	commands := &admin.Capylink{}
	privileged.POST("/commands/send", commands.SendCmd)
	privileged.GET("/commands/status", commands.Status)
	privileged.GET("/commands", commands.CmdList)
	privileged.POST("/commands/delete", commands.CmdDelete)
	privileged.POST("/commands", commands.CmdCreate)
	privileged.POST("/commands/update", commands.CmdUpdate)
}

func bindDirectory(rg *gin.RouterGroup) {
	tags := &admin.Tag{}
	rg.GET("/tags", tags.List)
	rg.GET("/tags/:id", tags.Detail)
	rg.POST("/tags", tags.Create)
	rg.POST("/tags/update", tags.Update)
	rg.POST("/tags/delete", tags.Delete)

	books := &admin.AddressBook{}
	rg.GET("/address-books", books.List)
	rg.POST("/address-books/delete", books.Delete)
	rg.POST("/address-books/batch-create-from-devices", books.BatchCreateFromPeers)

	collections := &admin.AddressBookCollection{}
	rg.GET("/address-books/collections", collections.List)
	rg.GET("/address-books/collections/:id", collections.Detail)
	rg.POST("/address-books/collections", collections.Create)
	rg.POST("/address-books/collections/update", collections.Update)
	rg.POST("/address-books/collections/delete", collections.Delete)
}

func bindRecords(rg *gin.RouterGroup) {
	audits := &admin.Audit{}
	rg.GET("/audits", audits.ConnList)
	rg.POST("/audits/delete", audits.ConnDelete)
	rg.POST("/audits/batch-delete", audits.BatchConnDelete)
	rg.GET("/audits/files", audits.FileList)
	rg.POST("/audits/files/delete", audits.FileDelete)
	rg.POST("/audits/files/batch-delete", audits.BatchFileDelete)

	logs := &admin.LoginLog{}
	rg.GET("/login-logs", logs.List)
	rg.POST("/login-logs/delete", logs.Delete)
	rg.POST("/login-logs/batch-delete", logs.BatchDelete)

	tokens := &admin.UserToken{}
	rg.GET("/user-tokens", tokens.List)
	rg.POST("/user-tokens/delete", tokens.Delete)
	rg.POST("/user-tokens/batch-delete", tokens.BatchDelete)

	shares := &admin.ShareRecord{}
	rg.GET("/shares", shares.List)
	rg.POST("/shares/delete", shares.Delete)
	rg.POST("/shares/batch-delete", shares.BatchDelete)
}

func bindPersonal(me *gin.RouterGroup) {
	llm := &my.LLM{}
	me.GET("/llm/models", llm.Models)
	me.POST("/llm/chat", llm.Chat)
	me.POST("/agent/turn", llm.AgentTurn)

	shares := &my.ShareRecord{}
	me.GET("/shares", shares.List)
	me.POST("/shares/delete", shares.Delete)
	me.POST("/shares/batch-delete", shares.BatchDelete)

	books := &my.AddressBook{}
	me.GET("/address-books", books.List)
	me.POST("/address-books", books.Create)
	me.POST("/address-books/update", books.Update)
	me.POST("/address-books/delete", books.Delete)
	me.POST("/address-books/batch-create-from-devices", books.BatchCreateFromPeers)
	me.POST("/address-books/batch-update-tags", books.BatchUpdateTags)

	tags := &my.Tag{}
	me.GET("/tags", tags.List)
	me.POST("/tags", tags.Create)
	me.POST("/tags/update", tags.Update)
	me.POST("/tags/delete", tags.Delete)

	collections := &my.AddressBookCollection{}
	me.GET("/address-books/collections", collections.List)
	me.POST("/address-books/collections", collections.Create)
	me.POST("/address-books/collections/update", collections.Update)
	me.POST("/address-books/collections/delete", collections.Delete)

	devices := &my.Peer{}
	me.GET("/devices", devices.List)
	me.POST("/devices/update", devices.UpdateAlias)
	me.POST("/devices/device-credential", middleware.DeviceCredentialTransport(), devices.ResolveDeviceCredential)
	me.POST("/devices/batch-update-tags", devices.BatchUpdateTags)
	me.POST("/devices/share", devices.ShareByWebClient)

	logs := &my.LoginLog{}
	me.GET("/login-logs", logs.List)
	me.POST("/login-logs/delete", logs.Delete)
	me.POST("/login-logs/batch-delete", logs.BatchDelete)
}
