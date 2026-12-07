package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http"
	"github.com/lejianwen/rustdesk-api/v2/lib/cache"
	"github.com/lejianwen/rustdesk-api/v2/lib/ipregion"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/lib/lock"
	"github.com/lejianwen/rustdesk-api/v2/lib/logger"
	"github.com/lejianwen/rustdesk-api/v2/lib/orm"
	"github.com/lejianwen/rustdesk-api/v2/lib/upload"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/spf13/cobra"
	"gorm.io/gorm/clause"
)

const DatabaseVersion = 273

// @title 管理系统API
// @version 1.0
// @description 接口
// @basePath /api
// @securityDefinitions.apikey token
// @in header
// @name api-token
// @securitydefinitions.apikey BearerAuth
// @in header
// @name Authorization

var rootCmd = &cobra.Command{
	Use:   "apimain",
	Short: "capylink API server",
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		InitGlobal()
	},
	Run: func(cmd *cobra.Command, args []string) {
		ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
		err := service.RecoverExpiredLLMPoints(ctx, 0)
		cancel()
		if err != nil {
			global.Logger.Warn(err)
		}
		global.Logger.Info("API SERVER START")
		http.ApiInit()
	},
}

var resetPwdCmd = &cobra.Command{
	Use:     "reset-admin-pwd [pwd]",
	Example: "reset-admin-pwd 123456",
	Short:   "Reset Admin Password",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		pwd := args[0]
		admin := service.AllService.UserService.InfoById(1)
		if admin.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err := service.AllService.UserService.UpdatePassword(admin, pwd)
		if err != nil {
			global.Logger.Error("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success! ")
	},
}
var resetUserPwdCmd = &cobra.Command{
	Use:     "reset-pwd [userId] [pwd]",
	Example: "reset-pwd 2 123456",
	Short:   "Reset User Password",
	Args:    cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		userId := args[0]
		pwd := args[1]
		uid, err := strconv.Atoi(userId)
		if err != nil {
			global.Logger.Warn("userId must be int!")
			return
		}
		if uid <= 0 {
			global.Logger.Warn("userId must be greater than 0! ")
			return
		}
		u := service.AllService.UserService.InfoById(uint(uid))
		if u.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err = service.AllService.UserService.UpdatePassword(u, pwd)
		if err != nil {
			global.Logger.Warn("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success!")
	},
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&global.ConfigPath, "config", "c", "./conf/config.yaml", "choose config file")
	rootCmd.AddCommand(resetPwdCmd, resetUserPwdCmd)
}
func main() {
	defer ipregion.Close()
	if err := rootCmd.Execute(); err != nil {
		global.Logger.Error(err)
		os.Exit(1)
	}
}

func InitGlobal() {
	//配置解析
	global.Viper = config.Init(&global.Config, global.ConfigPath)
	if err := ipregion.Init(global.Config.Gin.ResourcesPath); err != nil {
		panic(err)
	}

	//日志
	global.Logger = logger.New(&logger.Config{
		Path:         global.Config.Logger.Path,
		Level:        global.Config.Logger.Level,
		ReportCaller: global.Config.Logger.ReportCaller,
	})

	global.InitI18n()

	//redis
	global.Redis = redis.NewClient(&redis.Options{
		Addr:     global.Config.Redis.Addr,
		Password: global.Config.Redis.Password,
		DB:       global.Config.Redis.Db,
	})

	//cache
	if global.Config.Cache.Type == cache.TypeFile {
		fc := cache.NewFileCache()
		fc.SetDir(global.Config.Cache.FileDir)
		global.Cache = fc
	} else if global.Config.Cache.Type == cache.TypeRedis {
		global.Cache = cache.NewRedis(&redis.Options{
			Addr:     global.Config.Cache.RedisAddr,
			Password: global.Config.Cache.RedisPwd,
			DB:       global.Config.Cache.RedisDb,
		})
	}
	//gorm
	if global.Config.Gorm.Type == config.TypeMysql {

		dsn := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local&tls=%s",
			global.Config.Mysql.Username,
			global.Config.Mysql.Password,
			global.Config.Mysql.Addr,
			global.Config.Mysql.Dbname,
			global.Config.Mysql.Tls,
		)

		global.DB = orm.NewMysql(&orm.MysqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else if global.Config.Gorm.Type == config.TypePostgresql {
		dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s TimeZone=%s",
			global.Config.Postgresql.Host,
			global.Config.Postgresql.Port,
			global.Config.Postgresql.User,
			global.Config.Postgresql.Password,
			global.Config.Postgresql.Dbname,
			global.Config.Postgresql.Sslmode,
			global.Config.Postgresql.TimeZone,
		)
		global.DB = orm.NewPostgresql(&orm.PostgresqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else {
		//sqlite
		global.DB = orm.NewSqlite(&orm.SqliteConfig{
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	}

	//validator
	global.ApiInitValidator()

	//oss
	global.Oss = &upload.Oss{
		AccessKeyId:     global.Config.Oss.AccessKeyId,
		AccessKeySecret: global.Config.Oss.AccessKeySecret,
		Host:            global.Config.Oss.Host,
		CallbackUrl:     global.Config.Oss.CallbackUrl,
		ExpireTime:      global.Config.Oss.ExpireTime,
		MaxByte:         global.Config.Oss.MaxByte,
	}

	//jwt
	//fmt.Println(global.Config.Jwt.PrivateKey)
	global.Jwt = jwt.NewJwt(global.Config.Jwt.Key, global.Config.Jwt.ExpireDuration)
	//locker
	global.Lock = lock.NewLocal()

	//service
	service.New(&global.Config, global.DB, global.Logger, global.Jwt, global.Lock)

	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{
		CaptchaThreshold: global.Config.App.CaptchaThreshold,
		BanThreshold:     global.Config.App.BanThreshold,
		AttemptsWindow:   10 * time.Minute,
		BanDuration:      30 * time.Minute,
	})
	global.LoginLimiter.RegisterProvider(utils.B64StringCaptchaProvider{})
	InitDatabase()
}

// InitDatabase only creates the schema for a fresh installation.
// Existing deployments must apply schema changes manually before startup.
func InitDatabase() {
	db := global.DB

	if global.Config.Gorm.Type == config.TypeMysql {
		//检查存不存在数据库，不存在则创建
		dbName := db.Migrator().CurrentDatabase()
		if dbName == "" {
			dbName = global.Config.Mysql.Dbname
			// 移除 DSN 中的数据库名称，以便初始连接时不指定数据库
			dsnWithoutDB := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local",
				global.Config.Mysql.Username,
				global.Config.Mysql.Password,
				global.Config.Mysql.Addr,
				"",
			)

			//新链接
			dbWithoutDB := orm.NewMysql(&orm.MysqlConfig{
				Dsn: dsnWithoutDB,
			}, global.Logger)
			// 获取底层的 *sql.DB 对象，并确保在程序退出时关闭连接
			sqlDBWithoutDB, err := dbWithoutDB.DB()
			if err != nil {
				global.Logger.Errorf("获取底层 *sql.DB 对象失败: %v", err)
				return
			}
			defer func() {
				if err := sqlDBWithoutDB.Close(); err != nil {
					global.Logger.Errorf("关闭连接失败: %v", err)
				}
			}()

			err = dbWithoutDB.Exec("CREATE DATABASE IF NOT EXISTS " + dbName + " DEFAULT CHARSET utf8mb4").Error
			if err != nil {
				global.Logger.Error(err)
				return
			}
		}
	}

	if db.Migrator().HasTable(&model.Version{}) {
		return
	}
	if err := CreateDatabaseSchema(); err != nil {
		global.Logger.Fatalf("database initialization failed: %v", err)
	}
}

func CreateDatabaseSchema() error {
	global.Logger.Info("Initializing database schema")
	userDB := global.DB
	if userDB.Dialector.Name() == "mysql" {
		userDB = userDB.Set("gorm:table_options", " COMMENT = '账号及个人资料'")
	}
	if err := userDB.AutoMigrate(&model.User{}); err != nil {
		return err
	}
	if userDB.Dialector.Name() == "postgres" {
		if err := userDB.Exec("COMMENT ON TABLE users IS '账号及个人资料'").Error; err != nil {
			return err
		}
		if err := userDB.Exec("COMMENT ON COLUMN users.ldap_synced IS '是否由 LDAP 目录映射'").Error; err != nil {
			return err
		}
		if err := userDB.Exec("COMMENT ON COLUMN users.ldap_permission_revision IS '已确认 LDAP 撤权的并发校验修订号'").Error; err != nil {
			return err
		}
		if err := userDB.Exec("COMMENT ON COLUMN users.points IS '用户积分余额（整数）'").Error; err != nil {
			return err
		}
	}
	if err := global.DB.AutoMigrate(
		&model.UserToken{},
		&model.Tag{},
		&model.AddressBook{},
		&model.Peer{},
		&model.Group{},
		&model.UserThird{},
		&model.Oauth{},
		&model.LoginLog{},
		&model.AuditConn{},
		&model.AuditFile{},
		&model.AddressBookCollection{},
		&model.ServerCmd{},
	); err != nil {
		return err
	}
	ldapDB := global.DB
	const ldapComment = "'LDAP 目录登录与用户映射配置'"
	if ldapDB.Dialector.Name() == "mysql" {
		ldapDB = ldapDB.Set("gorm:table_options", " COMMENT = "+ldapComment)
	}
	if err := ldapDB.AutoMigrate(&model.LdapSetting{}); err != nil {
		return err
	}
	if ldapDB.Dialector.Name() == "postgres" {
		if err := ldapDB.Exec("COMMENT ON TABLE ldap_settings IS " + ldapComment).Error; err != nil {
			return err
		}
	}
	verificationDB := global.DB
	const verificationComment = "'首次 LDAP 管理员账号的待复核记录'"
	if verificationDB.Dialector.Name() == "mysql" {
		verificationDB = verificationDB.Set("gorm:table_options", " COMMENT = "+verificationComment)
	}
	if err := verificationDB.AutoMigrate(&model.LdapAccountVerification{}); err != nil {
		return err
	}
	if verificationDB.Dialector.Name() == "postgres" {
		if err := verificationDB.Exec("COMMENT ON TABLE ldap_account_verifications IS " + verificationComment).Error; err != nil {
			return err
		}
		if err := verificationDB.Exec("COMMENT ON COLUMN ldap_account_verifications.email IS '待复核 LDAP 账号的主邮箱'").Error; err != nil {
			return err
		}
		if err := verificationDB.Exec("COMMENT ON COLUMN ldap_account_verifications.revision IS 'LDAP 账号复核的随机修订标识'").Error; err != nil {
			return err
		}
	}
	if err := ldapDB.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&model.LdapSetting{Id: model.LdapSettingID, TlsVerify: true}).Error; err != nil {
		return err
	}
	platformDB := global.DB
	platformComment := "'平台运行设置'"
	if platformDB.Dialector.Name() == "mysql" {
		platformDB = platformDB.Set("gorm:table_options", " COMMENT = "+platformComment)
	}
	if err := platformDB.AutoMigrate(&model.PlatformSetting{}); err != nil {
		return err
	}
	if platformDB.Dialector.Name() == "postgres" {
		if err := platformDB.Exec("COMMENT ON TABLE platform_settings IS " + platformComment).Error; err != nil {
			return err
		}
	}
	llmDB := global.DB
	const llmComment = "'各大模型服务商的连接与模型配置'"
	if llmDB.Dialector.Name() == "mysql" {
		llmDB = llmDB.Set("gorm:table_options", " COMMENT = "+llmComment)
	}
	if err := llmDB.AutoMigrate(&model.LLMSetting{}); err != nil {
		return err
	}
	if llmDB.Dialector.Name() == "postgres" {
		if err := llmDB.Exec("COMMENT ON TABLE llm_settings IS " + llmComment).Error; err != nil {
			return err
		}
	}
	codeDB := global.DB
	codeComment := "'邮箱注册及找回密码验证码'"
	if codeDB.Dialector.Name() == "mysql" {
		codeDB = codeDB.Set("gorm:table_options", " COMMENT = "+codeComment)
	}
	if err := codeDB.AutoMigrate(&model.EmailCode{}); err != nil {
		return err
	}
	if codeDB.Dialector.Name() == "postgres" {
		if err := codeDB.Exec("COMMENT ON TABLE email_codes IS " + codeComment).Error; err != nil {
			return err
		}
	}
	const shareRecordComment = "'Web Client 分享及对应的地址簿或设备记录'"
	shareDB := global.DB
	dialect := shareDB.Dialector.Name()
	if dialect == "mysql" {
		shareDB = shareDB.Set("gorm:table_options", " COMMENT = "+shareRecordComment)
	}
	if err := shareDB.AutoMigrate(&model.ShareRecord{}); err != nil {
		return err
	}
	if dialect == "postgres" {
		if err := shareDB.Exec("COMMENT ON TABLE share_records IS " + shareRecordComment).Error; err != nil {
			return err
		}
		if err := shareDB.Exec("COMMENT ON COLUMN share_records.started_at IS '首次使用分享链接的时间'").Error; err != nil {
			return err
		}
	}
	locationDB := global.DB
	const locationComment = "'服务命令中观测到的IP及其最近归属地'"
	if dialect == "mysql" {
		locationDB = locationDB.Set("gorm:table_options", " COMMENT = "+locationComment)
	}
	if err := locationDB.AutoMigrate(&model.IPLocation{}); err != nil {
		return err
	}
	if dialect == "postgres" {
		if err := locationDB.Exec("COMMENT ON TABLE ip_locations IS " + locationComment).Error; err != nil {
			return err
		}
	}
	if err := global.DB.AutoMigrate(&model.Version{}); err != nil {
		return err
	}
	if err := global.DB.Create(&model.Version{Version: DatabaseVersion}).Error; err != nil {
		return err
	}
	//首次安装只创建默认分组，首个管理员由邮箱注册流程创建。
	localizer := global.Localizer("")
	defaultGroup, _ := localizer.LocalizeMessage(&i18n.Message{
		ID: "DefaultGroup",
	})
	group := &model.Group{
		Name: defaultGroup,
		Type: model.GroupTypeDefault,
	}
	service.AllService.GroupService.Create(group)

	shareGroup, _ := localizer.LocalizeMessage(&i18n.Message{
		ID: "ShareGroup",
	})
	groupShare := &model.Group{
		Name: shareGroup,
		Type: model.GroupTypeShare,
	}
	service.AllService.GroupService.Create(groupShare)
	return nil
}
