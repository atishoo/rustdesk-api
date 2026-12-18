package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
)

func TestComputerUseTransportRequiresHTTPS(t *testing.T) {
	previousProxies := global.Config.Gin.TrustProxy
	t.Cleanup(func() { global.Config.Gin.TrustProxy = previousProxies })
	global.Config.Gin.TrustProxy = "192.0.2.5"
	engine := gin.New()
	engine.POST("/poll", ComputerUseTransport(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	for _, test := range []struct {
		name, scheme, remote, forwarded string
		status                          int
	}{
		{"plain HTTP", "http", "192.0.2.5:1234", "http", http.StatusForbidden},
		{"untrusted forwarded header", "http", "192.0.2.6:1234", "https", http.StatusForbidden},
		{"trusted TLS proxy", "http", "192.0.2.5:1234", "https", http.StatusNoContent},
		{"direct TLS", "https", "192.0.2.6:1234", "", http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, test.scheme+"://capylink.example/poll", nil)
			req.RemoteAddr = test.remote
			req.Header.Set("X-Forwarded-Proto", test.forwarded)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			if response.Code != test.status {
				t.Fatalf("got HTTP %d, want HTTP %d", response.Code, test.status)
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
