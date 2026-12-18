package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"golang.org/x/net/idna"
)

func isTrustedProxy(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	addr := net.ParseIP(host)
	for _, proxy := range global.Config.Gin.TrustedProxies() {
		if ip := net.ParseIP(proxy); ip != nil && ip.Equal(addr) {
			return true
		}
		if _, network, err := net.ParseCIDR(proxy); err == nil && network.Contains(addr) {
			return true
		}
	}
	return false
}

func DeviceCredentialTransport() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		c.Next()
	}
}

func urlOrigin(u *url.URL) string {
	hostname := u.Hostname()
	if u.User != nil || hostname == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Host)
	if literal, suffix, ok := strings.Cut(host, "]"); ok && strings.HasPrefix(literal, "[") {
		if addr, err := netip.ParseAddr(literal[1:]); err == nil && addr.Is6() && addr.Zone() == "" {
			host = "[" + addr.String() + "]" + suffix
		}
	} else if strings.IndexFunc(hostname, func(r rune) bool { return r > unicode.MaxASCII }) >= 0 {
		ascii, err := idna.Lookup.ToASCII(hostname)
		if err != nil || ascii == "" {
			return ""
		}
		host = ascii + strings.TrimPrefix(u.Host, hostname)
	}
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return u.Scheme + "://" + host
}

func normalizeOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path != "" || strings.ContainsAny(raw, "?#") {
		return ""
	}
	return urlOrigin(u)
}

// AdminRedirectOriginAllowed 只允许配置中的 OAuth 控制台回跳来源。
func AdminRedirectOriginAllowed(origin string) bool {
	origin = normalizeOrigin(origin)
	if origin == "" {
		return false
	}
	for _, address := range []string{global.Config.Capylink.ApiServer, global.Config.App.AdminURL} {
		if u, err := url.Parse(address); err == nil && origin == urlOrigin(u) {
			return true
		}
	}
	for _, allowed := range strings.Split(global.Config.App.AdminOrigins, ",") {
		if origin == normalizeOrigin(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func AdminRedirectAllowed(redirect, origin string) bool {
	target, err := url.Parse(redirect)
	return err == nil && !strings.ContainsAny(redirect, "?#") && urlOrigin(target) == normalizeOrigin(origin) && AdminRedirectOriginAllowed(origin)
}

// APICors 允许任意 HTTP(S) 站点访问 API。登录回跳单独校验可信来源。
func APICors() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/webclient/") {
			// The static console imports the remote module, workers and WASM from the API.
			c.Header("Access-Control-Allow-Origin", "*")
			c.Next()
			return
		}
		c.Header("Vary", "Origin")
		if origin := c.GetHeader("Origin"); origin != "" {
			if normalizeOrigin(origin) == "" {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			c.Header("Access-Control-Allow-Origin", origin)
		}
		if c.Request.Method == http.MethodOptions {
			c.Header("Access-Control-Allow-Headers", "api-token, Content-Type, Authorization, X-Computer-Use-Time, X-Computer-Use-Signature")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
