package router

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/controller/web"
)

func WebInit(g *gin.Engine) {
	i := &web.Index{}
	g.GET("/webclient-config/index.js", i.ConfigJs)
	g.StaticFS("/webclient", http.Dir(global.Config.Gin.ResourcesPath+"/web"))
}
