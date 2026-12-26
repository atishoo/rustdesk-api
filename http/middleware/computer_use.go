package middleware

import "github.com/gin-gonic/gin"

func ComputerUseTransport() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}
