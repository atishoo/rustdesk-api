package api

import "github.com/lejianwen/rustdesk-api/v2/model"

type DeviceInfoInLogin struct {
	Name string `json:"name" label:"name"`
	Os   string `json:"os" label:"os"`
	Type string `json:"type" label:"type"`
}

type LoginForm struct {
	AutoLogin  bool                 `json:"autoLogin" label:"自动登录"`
	DeviceInfo DeviceInfoInLogin    `json:"deviceInfo" label:"设备信息"`
	Id         model.DeviceIdentity `json:"id"  label:"id"`
	Type       string               `json:"type"  label:"type"`
	Uuid       model.DeviceIdentity `json:"uuid"  label:"uuid"`
	model.NativeLoginCredentials
}
