package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func ComputerUseTransport() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.TLS == nil &&
			(c.GetHeader("X-Forwarded-Proto") != "https" || !isTrustedProxy(c.Request.RemoteAddr)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Computer Use requires HTTPS"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}
