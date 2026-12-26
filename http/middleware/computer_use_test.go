package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestComputerUseTransport(t *testing.T) {
	engine := gin.New()
	engine.POST("/poll", ComputerUseTransport(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, scheme+"://capylink.example/poll", nil)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			if response.Code != http.StatusNoContent {
				t.Fatalf("got HTTP %d, want HTTP %d", response.Code, http.StatusNoContent)
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected Cache-Control: %q", response.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestAPICorsHandlesPreflight(t *testing.T) {
	engine := gin.New()
	engine.Use(APICors())
	for _, path := range []string{"/auth/login", "/api/computer-use/request"} {
		engine.POST(path, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodOptions, "http://api.example"+path, nil)
		req.Header.Set("Origin", "https://console.example:8443")
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)

		if response.Code != http.StatusNoContent {
			t.Fatalf("%s: got HTTP %d, want HTTP %d", path, response.Code, http.StatusNoContent)
		}
		if response.Header().Get("Access-Control-Allow-Origin") != "https://console.example:8443" {
			t.Fatalf("%s: missing CORS origin header: %q", path, response.Header())
		}
	}
}
