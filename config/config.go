package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	DebugMode     = "debug"
	ReleaseMode   = "release"
	DefaultConfig = "conf/config.yaml"
)

type App struct {
	ShowSwagger      int           `mapstructure:"show-swagger"`
	TokenExpire      time.Duration `mapstructure:"token-expire"`
	WebSso           bool          `mapstructure:"web-sso"`
	AdminURL         string        `mapstructure:"admin-url"`
	AdminOrigins     string        `mapstructure:"admin-origins"`
	CaptchaThreshold int           `mapstructure:"captcha-threshold"`
	BanThreshold     int           `mapstructure:"ban-threshold"`
}
type Admin struct {
	IdServerPort    int `mapstructure:"id-server-port"`
	RelayServerPort int `mapstructure:"relay-server-port"`
}
type SMTP struct {
	Host     string `mapstructure:"host"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	Port     int    `mapstructure:"port"`
	Crypto   string `mapstructure:"crypto"`
}
type Config struct {
	Lang       string `mapstructure:"lang"`
	App        App
	Admin      Admin
	SMTP       SMTP `mapstructure:"smtp"`
	Gorm       Gorm
	Mysql      Mysql
	Postgresql Postgresql
	Gin        Gin
	Logger     Logger
	Redis      Redis
	Cache      Cache
	Oss        Oss
	Jwt        Jwt
	Capylink   Capylink
}

// Init 初始化配置
func Init(rowVal *Config, path string) *viper.Viper {
	if path == "" {
		path = DefaultConfig
	}
	v := viper.New()
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix("CAPYLINK_API")
	v.SetDefault("app.captcha-threshold", -1)
	v.SetDefault("app.ban-threshold", 10)
	v.SetDefault("jwt.expire-duration", 168*time.Hour)
	for _, key := range []string{
		"app.admin-url", "app.admin-origins", "gin.trust-proxy", "jwt.key",
		"admin.id-server-port", "admin.relay-server-port",
		"capylink.id-server", "capylink.relay-server", "capylink.api-server", "capylink.ws-host",
		"capylink.key", "capylink.webclient-share-api-server", "capylink.device-credential-key",
	} {
		if err := v.BindEnv(key); err != nil {
			panic(err)
		}
	}
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	err := v.ReadInConfig()
	if err != nil {
		panic(fmt.Errorf("Fatal error config file: %s \n", err))
	}
	/*
		v.WatchConfig()


			//监听配置修改没什么必要
			v.OnConfigChange(func(e fsnotify.Event) {
				//配置文件修改监听
				fmt.Println("config file changed:", e.Name)
				if err2 := v.Unmarshal(rowVal); err2 != nil {
					fmt.Println(err2)
				}
			})
	*/
	if err := v.Unmarshal(rowVal); err != nil {
		panic(fmt.Errorf("Fatal error config: %s \n", err))
	}
	if rowVal.Jwt.Key != "" && rowVal.Jwt.ExpireDuration <= 0 {
		panic("jwt.expire-duration must be positive when JWT is enabled")
	}
	if _, err := rowVal.Capylink.DeviceCredentialKeyBytes(); err != nil {
		panic(err)
	}
	if err := rowVal.Capylink.ValidateComputerUseDevices(); err != nil {
		panic(err)
	}
	shareAPI := httpBaseURL("capylink.webclient-share-api-server", rowVal.Capylink.WebclientShareApiServer)
	rowVal.Capylink.WebclientShareApiServer = strings.TrimRight(shareAPI, "/")
	rowVal.App.AdminURL = httpBaseURL("app.admin-url", rowVal.App.AdminURL)
	if rowVal.App.AdminURL == "" {
		rowVal.App.AdminURL = strings.TrimRight(rowVal.Capylink.ApiServer, "/") + "/_admin/"
	}
	if rowVal.App.BanThreshold > 0 && rowVal.App.CaptchaThreshold >= rowVal.App.BanThreshold {
		panic(fmt.Errorf("app.captcha-threshold (%d) must be lower than app.ban-threshold (%d) when both are enabled",
			rowVal.App.CaptchaThreshold, rowVal.App.BanThreshold))
	}
	if rowVal.Admin.IdServerPort == 0 {
		rowVal.Admin.IdServerPort = DefaultIdServerPort
	}
	if rowVal.Admin.RelayServerPort == 0 {
		rowVal.Admin.RelayServerPort = DefaultRelayServerPort
	}
	return v
}

func httpBaseURL(name, address string) string {
	address = strings.TrimSpace(address)
	if address == "" {
		return ""
	}
	base, err := url.Parse(address)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || strings.ContainsAny(address, "?#") {
		panic(name + " must be an absolute HTTP(S) URL without user information, query, or fragment")
	}
	if port := base.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			panic(name + " has an invalid port")
		}
	}
	return base.String()
}

// ReadEnv 读取环境变量
func ReadEnv(rowVal interface{}) *viper.Viper {
	v := viper.New()
	v.AutomaticEnv()
	if err := v.Unmarshal(rowVal); err != nil {
		fmt.Println(err)
	}
	return v
}
