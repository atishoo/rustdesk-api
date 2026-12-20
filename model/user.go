package model

type NativeLoginCredentials struct {
	Email    string `json:"email" validate:"required,email,lte=254" label:"邮箱"`
	Password string `json:"password,omitempty" validate:"required" label:"密码"`
}

// DefaultUserGroupID 是个人地址簿 GUID 的首段。
const DefaultUserGroupID = 1

type User struct {
	IdModel
	Email                  string     `json:"email" gorm:"size:254;not null;uniqueIndex;comment:账号唯一登录邮箱"`
	Password               string     `json:"-" gorm:"default:'';not null;"`
	Nickname               string     `json:"nickname" gorm:"size:32;not null;comment:用户显示昵称"`
	Avatar                 string     `json:"avatar" gorm:"default:'';not null;comment:本地上传头像公开路径，空值使用文字头像"`
	GroupId                uint       `json:"-" gorm:"default:0;not null;index"`
	LdapSynced             bool       `json:"-" gorm:"default:false;not null;comment:是否由 LDAP 目录映射"`
	LdapPermissionRevision uint64     `json:"-" gorm:"default:0;not null;comment:已确认 LDAP 撤权的并发校验修订号"`
	IsAdmin                *bool      `json:"is_admin" gorm:"default:0;not null;"`
	Status                 StatusCode `json:"status" gorm:"default:1;not null;"`
	Points                 int64      `json:"points" gorm:"not null;default:0;check:chk_users_points_nonnegative,points >= 0;comment:用户积分余额（整数）"`
	LLMReservedPoints      int64      `json:"-" gorm:"column:llm_reserved_points;not null;default:0;comment:尚未结算的大模型预扣积分"`
	LLMReservationID       string     `json:"-" gorm:"column:llm_reservation_id;size:36;not null;default:'';comment:当前大模型预扣请求的唯一标识"`
	LLMReservationExpiry   int64      `json:"-" gorm:"column:llm_reservation_expiry;not null;default:0;index;comment:大模型预扣租约到期时间（Unix 秒）"`
	Remark                 string     `json:"remark" gorm:"default:'';not null;"`
	TimeModel
}

type UserList struct {
	Users []*User `json:"list,omitempty"`
	Pagination
}

var UserRouteNames = []string{
	"MyTagList", "MyAddressBookList", "MyInfo", "MyAddressBookCollection", "MyPeer", "MyShareRecordList", "MyLoginLog",
}
var AdminRouteNames = []string{"*"}
