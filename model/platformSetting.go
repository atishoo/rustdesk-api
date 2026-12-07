package model

// PlatformSetting stores administrator-controlled platform switches.
type PlatformSetting struct {
	Id              uint `gorm:"primaryKey;comment:平台设置主键" json:"id"`
	RegisterEnabled bool `gorm:"not null;comment:是否允许邮箱验证码注册" json:"register"`
	TimeModel
}

// LLMSetting stores one provider connection and the models exposed through it.
type LLMSetting struct {
	Id       uint       `gorm:"primaryKey;comment:大模型配置主键" json:"id"`
	Revision uint64     `gorm:"not null;comment:大模型配置修订号" json:"revision"`
	Provider string     `gorm:"size:32;not null;comment:大模型请求规范标识" json:"provider"`
	Name     string     `gorm:"size:64;uniqueIndex;not null;comment:管理员设置的服务商显示名称" json:"name"`
	BaseURL  string     `gorm:"type:text;not null;comment:大模型服务 API 基础地址" json:"base_url"`
	Models   []LLMModel `gorm:"serializer:json;type:text;not null;comment:按展示顺序保存的模型 ID、显示名称、积分单价、输入类型和思考强度" json:"models"`
	APIKey   string     `gorm:"type:text;not null;comment:仅由服务端使用的大模型 API Key" json:"-"`
}

type LLMModel struct {
	ID string `json:"id"`
	LLMModelDetails
}

type LLMModelDetails struct {
	Name             string   `json:"name,omitempty"`
	InputPrice       string   `json:"input_price,omitempty"`
	OutputPrice      string   `json:"output_price,omitempty"`
	InputTypes       []string `json:"input_types,omitempty"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
}
