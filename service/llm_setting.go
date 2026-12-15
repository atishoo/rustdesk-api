package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrLLMConflict      = errors.New("大模型配置已变更，请重新加载后再操作")
	ErrLLMChatConflict  = errors.New("大模型配置已变更，请重新选择模型后重试")
	ErrLLMModelRemoved  = errors.New("所选模型已移除，请重新选择模型")
	ErrLLMChatBusy      = errors.New("当前账号有一条消息正在处理，请稍后重试")
	errLLMPoints        = errors.New("积分不足，无法使用当前模型")
	errLLMPointsExpired = errors.New("积分预扣已过期，请重新发送")
	errLLMStorage       = errors.New("无法读取或保存大模型配置，请检查数据库结构和连接")
	errLLMModelID       = errors.New("请输入有效的模型 ID")
	llmPricePattern     = regexp.MustCompile(`^\d{1,9}(\.\d{1,8})?$`)
	llmSnapshotSuffix   = regexp.MustCompile(`-(?:\d{4}-\d{2}-\d{2}|\d{8})$`)
)

type llmProvider struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	BaseURL     string   `json:"base_url"`
	EditableURL bool     `json:"editable_url"`
	RequiresKey bool     `json:"requires_key"`
	ModelHint   string   `json:"model_hint,omitempty"`
	InputTypes  []string `json:"input_types"`
}

const (
	llmOpenAIResponsesCompatible = "openai-responses-compatible"
	llmAnthropicCompatible       = "anthropic-compatible"
)

var llmProviders = []llmProvider{
	{ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", RequiresKey: true},
	{ID: "anthropic", Name: "Anthropic Claude", BaseURL: "https://api.anthropic.com/v1", RequiresKey: true},
	{ID: "gemini", Name: "Google Gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", RequiresKey: true},
	{ID: "grok", Name: "Grok", BaseURL: "https://api.x.ai/v1", RequiresKey: true},
	{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com", RequiresKey: true},
	{ID: "qwen", Name: "阿里云百炼（通义千问）", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		EditableURL: true, RequiresKey: true},
	{ID: "doubao", Name: "火山方舟（豆包）", BaseURL: "https://ark.cn-beijing.volces.com/api/v3", RequiresKey: true,
		ModelHint: "自动检测查询基础模型，可手动填写推理接入点 ID。"},
	{ID: "kimi", Name: "月之暗面 Kimi", BaseURL: "https://api.moonshot.cn/v1", RequiresKey: true},
	{ID: "glm", Name: "智谱 GLM", BaseURL: "https://open.bigmodel.cn/api/paas/v4", RequiresKey: true},
	{ID: "minimax", Name: "MiniMax", BaseURL: "https://api.minimax.cn/v1", EditableURL: true, RequiresKey: true},
	{ID: "ollama", Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", EditableURL: true},
	{ID: "openai-compatible", Name: "自定义 OpenAI 兼容（Chat Completions）", EditableURL: true},
	{ID: llmOpenAIResponsesCompatible, Name: "自定义 OpenAI 兼容（Responses）", EditableURL: true},
	{ID: llmAnthropicCompatible, Name: "自定义 Anthropic 兼容（Messages）", EditableURL: true},
}

type LLMConfig struct {
	model.LLMSetting
	APIKeySet bool `json:"api_key_set"`
}

type LLMConfigList struct {
	Providers []llmProvider `json:"providers"`
	Configs   []LLMConfig   `json:"configs"`
}

type LLMConfigInput struct {
	ID       uint             `json:"id"`
	Revision *uint64          `json:"revision" binding:"required"`
	Provider string           `json:"provider"`
	Name     string           `json:"name"`
	BaseURL  string           `json:"base_url"`
	Models   []model.LLMModel `json:"models"`
	Model    string           `json:"model"`
	APIKey   *string          `json:"api_key"`
}

type LLMTestResult struct {
	LatencyMS int64 `json:"latency_ms"`
}

type LLMMessage struct {
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	Attachments      []LLMAttachment `json:"attachments,omitempty"`
}

type LLMAttachment struct {
	Name     string `json:"name"`
	MIMEType string `json:"mime_type"`
	Data     string `json:"data"`
}

type LLMChatInput struct {
	ConfigID        uint         `json:"config_id"`
	Model           string       `json:"model"`
	Messages        []LLMMessage `json:"messages"`
	Revision        *uint64      `json:"revision"`
	ReasoningEffort string       `json:"reasoning_effort"`
}

type LLMModelOption struct {
	ConfigID          uint              `json:"config_id"`
	Revision          uint64            `json:"revision"`
	Provider          string            `json:"provider"`
	ProviderName      string            `json:"provider_name"`
	Model             string            `json:"model"`
	AttachmentFormats map[string]string `json:"attachment_formats"`
	ImageByteLimit    int               `json:"image_byte_limit,omitempty"`
	model.LLMModelDetails
}

func llmConfig(setting model.LLMSetting) LLMConfig {
	keySet := setting.APIKey != ""
	setting.APIKey = ""
	for i := range setting.Models {
		setting.Models[i].InputTypes = llmInputTypesWithText(setting.Models[i].InputTypes)
	}
	return LLMConfig{LLMSetting: setting, APIKeySet: keySet}
}

func GetLLMConfig(ctx context.Context) (LLMConfigList, error) {
	var settings []model.LLMSetting
	if err := DB.WithContext(ctx).Order("id").Find(&settings).Error; err != nil {
		return LLMConfigList{}, errLLMStorage
	}
	configs := make([]LLMConfig, 0, len(settings))
	for _, setting := range settings {
		configs = append(configs, llmConfig(setting))
	}
	providers := slices.Clone(llmProviders)
	for i := range providers {
		providers[i].InputTypes = llmProviderModelInputs(providers[i].ID)
	}
	return LLMConfigList{Providers: providers, Configs: configs}, nil
}

func ListLLMModels(ctx context.Context) ([]LLMModelOption, error) {
	var settings []model.LLMSetting
	if err := DB.WithContext(ctx).Select("id", "revision", "provider", "name", "models").Order("id").Find(&settings).Error; err != nil {
		return nil, errLLMStorage
	}
	models := make([]LLMModelOption, 0)
	for _, setting := range settings {
		provider := findLLMProvider(setting.Provider)
		if provider.ID == "" {
			continue
		}
		for _, configured := range setting.Models {
			configured.InputTypes = llmInputTypesWithText(configured.InputTypes)
			imageLimit := 0
			if slices.Contains(configured.InputTypes, "image") {
				imageLimit = llmImageByteLimit(provider.ID, configured.ID)
			}
			models = append(models, LLMModelOption{
				ConfigID: setting.Id, Revision: setting.Revision, Provider: provider.ID, ProviderName: setting.Name, Model: configured.ID,
				AttachmentFormats: llmModelAttachmentFormats(provider.ID, configured.InputTypes),
				ImageByteLimit:    imageLimit,
				LLMModelDetails:   configured.LLMModelDetails,
			})
		}
	}
	return models, nil
}

func llmInputTypesWithText(inputTypes []string) []string {
	if slices.Contains(inputTypes, "text") {
		return inputTypes
	}
	return append([]string{"text"}, inputTypes...)
}

func llmProviderModelInputs(provider string) []string {
	return append(slices.DeleteFunc(llmProviderInputTypes(provider), llmIsDocument), "document")
}

func llmIsDocument(kind string) bool {
	return kind == "pdf" || kind == "office" || kind == "opendocument"
}

func loadLLMSetting(ctx context.Context, id uint) (model.LLMSetting, error) {
	var setting model.LLMSetting
	if id == 0 {
		return setting, nil
	}
	err := DB.WithContext(ctx).First(&setting, id).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.LLMSetting{}, errLLMStorage
	}
	if isCustomLLM(setting.Provider) {
		setting.BaseURL, err = llmBaseURL(findLLMProvider(setting.Provider), setting.BaseURL)
		if err != nil {
			return model.LLMSetting{}, err
		}
	}
	return setting, nil
}

func SaveLLMConfig(ctx context.Context, input LLMConfigInput) (LLMConfig, error) {
	models, err := validateLLMModels(input.Provider, input.Models)
	if err != nil {
		return LLMConfig{}, err
	}
	setting, err := prepareLLMSetting(ctx, input)
	if err != nil {
		return LLMConfig{}, err
	}
	setting.Name = strings.TrimSpace(input.Name)
	if utf8.RuneCountInString(setting.Name) > 64 || strings.ContainsFunc(setting.Name, unicode.IsControl) {
		return LLMConfig{}, errors.New("服务商名称最多 64 字，且不能包含控制字符")
	}
	if setting.Name == "" {
		setting.Name = findLLMProvider(setting.Provider).Name
	}
	db := DB.WithContext(ctx)
	previousRevision := setting.Revision
	setting.Revision++
	setting.Models = models
	var result *gorm.DB
	if previousRevision == 0 {
		result = db.Create(&setting)
	} else {
		result = db.Model(&model.LLMSetting{}).Where("id = ? AND revision = ?", setting.Id, previousRevision).
			Select("revision", "name", "base_url", "models", "api_key").Updates(&setting)
	}
	if result.Error != nil {
		saveErr := result.Error
		if translator, ok := db.Dialector.(gorm.ErrorTranslator); ok {
			saveErr = translator.Translate(saveErr)
		}
		if errors.Is(saveErr, gorm.ErrDuplicatedKey) {
			return LLMConfig{}, errors.New("服务商名称已存在，请换一个名称")
		}
		return LLMConfig{}, errLLMStorage
	}
	if result.RowsAffected != 1 {
		return LLMConfig{}, ErrLLMConflict
	}
	return llmConfig(setting), nil
}

func DeleteLLMConfig(ctx context.Context, id uint, revision uint64) error {
	if id == 0 || revision == 0 {
		return ErrLLMConflict
	}
	result := DB.WithContext(ctx).Where("id = ? AND revision = ?", id, revision).Delete(&model.LLMSetting{})
	if result.Error != nil {
		return errLLMStorage
	}
	if result.RowsAffected != 1 {
		return ErrLLMConflict
	}
	return nil
}

func findLLMProvider(id string) llmProvider {
	for _, candidate := range llmProviders {
		if candidate.ID == id {
			return candidate
		}
	}
	return llmProvider{}
}

func validateLLMModels(provider string, input []model.LLMModel) ([]model.LLMModel, error) {
	if len(input) == 0 || len(input) > 32 {
		return nil, errors.New("请为服务商配置 1 到 32 个模型")
	}
	allowedInputs := llmProviderModelInputs(provider)
	seen := make(map[string]struct{}, len(input))
	for i, configured := range input {
		configured.ID = strings.TrimSpace(configured.ID)
		if !validLLMModel(configured.ID) {
			return nil, errLLMModelID
		}
		if !validLLMModelChoices(configured.InputTypes, allowedInputs) {
			return nil, fmt.Errorf("模型 %s 的输入类型有重复或不受当前接口支持", configured.ID)
		}
		configured.InputTypes = llmInputTypesWithText(configured.InputTypes)
		if !validLLMModelChoices(configured.ReasoningEfforts, llmProviderReasoningEfforts(provider, configured.ID)) {
			return nil, fmt.Errorf("模型 %s 的思考强度有重复或不受当前接口支持", configured.ID)
		}
		if _, exists := seen[configured.ID]; exists {
			return nil, errors.New("同一服务商的模型 ID 不能重复")
		}
		seen[configured.ID] = struct{}{}
		configured.Name = strings.TrimSpace(configured.Name)
		if utf8.RuneCountInString(configured.Name) > 100 || strings.ContainsFunc(configured.Name, unicode.IsControl) {
			return nil, errors.New("模型显示名称最多 100 字，且不能包含控制字符")
		}
		configured.InputPrice = strings.TrimSpace(configured.InputPrice)
		configured.OutputPrice = strings.TrimSpace(configured.OutputPrice)
		for _, price := range []string{configured.InputPrice, configured.OutputPrice} {
			if price != "" && !llmPricePattern.MatchString(price) {
				return nil, errors.New("模型价格须为非负金额，整数最多 9 位，小数最多 8 位")
			}
		}
		input[i] = configured
	}
	serialized, err := json.Marshal(input)
	if err != nil || len(serialized) > 65535 {
		return nil, errors.New("模型配置内容过长")
	}
	return input, nil
}

func validLLMModelChoices(choices, available []string) bool {
	for i, choice := range choices {
		if !slices.Contains(available, choice) || slices.Contains(choices[:i], choice) {
			return false
		}
	}
	return true
}

func validLLMModel(modelID string) bool {
	return modelID != "" && len(modelID) <= 255 && !strings.ContainsFunc(modelID, unicode.IsControl)
}

func prepareLLMSetting(ctx context.Context, input LLMConfigInput) (model.LLMSetting, error) {
	provider := findLLMProvider(input.Provider)
	if provider.ID == "" {
		return model.LLMSetting{}, errors.New("请选择大模型请求规范")
	}
	baseURL, err := llmBaseURL(provider, input.BaseURL)
	if err != nil {
		return model.LLMSetting{}, err
	}
	saved, err := loadLLMSetting(ctx, input.ID)
	if err != nil {
		return model.LLMSetting{}, err
	}
	if input.Revision == nil || saved.Revision != *input.Revision ||
		(input.ID != 0 && (saved.Id == 0 || saved.Provider != provider.ID)) {
		return model.LLMSetting{}, ErrLLMConflict
	}
	key := ""
	if input.APIKey != nil {
		key = strings.TrimSpace(*input.APIKey)
	} else if saved.Provider == provider.ID && saved.BaseURL == baseURL {
		key = saved.APIKey
	}
	if provider.RequiresKey && key == "" {
		return model.LLMSetting{}, errors.New("请填写当前服务商和 API 地址对应的 API Key")
	}
	if len(key) > 4096 || strings.ContainsFunc(key, func(r rune) bool { return r < '!' || r > '~' }) {
		return model.LLMSetting{}, errors.New("API Key 格式无效")
	}
	if key != "" && strings.HasPrefix(baseURL, "http://") {
		return model.LLMSetting{}, errors.New("使用 API Key 时，API 地址须为 HTTPS")
	}
	return model.LLMSetting{
		Id: saved.Id, Revision: saved.Revision, Provider: provider.ID, BaseURL: baseURL, APIKey: key,
	}, nil
}

func llmBaseURL(provider llmProvider, address string) (string, error) {
	address = strings.TrimRight(strings.TrimSpace(address), "/")
	if !provider.EditableURL {
		if address != "" && address != provider.BaseURL {
			return "", errors.New("请使用当前服务商的官方 API 地址")
		}
		return provider.BaseURL, nil
	}
	invalidAddress := errors.New("请输入有效的 API 基础地址")
	base, err := url.Parse(address)
	if err != nil || len(address) > 2048 || base.Hostname() == "" || base.User != nil ||
		strings.ContainsAny(address, "?#\\") || strings.ContainsFunc(address, unicode.IsSpace) ||
		strings.HasSuffix(base.Host, ":") || strings.Contains(base.Hostname(), "%") {
		return "", invalidAddress
	}
	if port := base.Port(); port != "" {
		portNumber, err := strconv.ParseUint(port, 10, 16)
		if err != nil || portNumber == 0 {
			return "", invalidAddress
		}
	}
	if base.Scheme != "https" && !(isCustomLLM(provider.ID) && base.Scheme == "http") {
		return "", errors.New("请使用 HTTPS API 地址，本机或内网的自部署服务可使用 HTTP")
	}
	if base.Path != "" && (path.Clean(base.Path) != base.Path || base.RawPath != "" ||
		strings.HasSuffix(base.Path, "/chat/completions") || strings.HasSuffix(base.Path, "/responses") ||
		strings.HasSuffix(base.Path, "/messages")) {
		return "", invalidAddress
	}
	base.Host = strings.ToLower(base.Host)
	if isCustomLLM(provider.ID) && base.Path == "" {
		base.Path = "/v1"
	}
	switch provider.ID {
	case "qwen":
		host := base.Hostname()
		officialHost := host == "dashscope.aliyuncs.com" || host == "dashscope-intl.aliyuncs.com" ||
			host == "cn-hongkong.dashscope.aliyuncs.com" || strings.HasSuffix(host, ".maas.aliyuncs.com")
		if !officialHost || (base.Port() != "" && base.Port() != "443") || base.Path != "/compatible-mode/v1" {
			return "", errors.New("请输入阿里云百炼官方地域或工作空间的兼容 API 地址")
		}
	case "minimax":
		if base.String() != provider.BaseURL && base.String() != "https://api.minimax.io/v1" {
			return "", errors.New("请输入 MiniMax 中国站或国际站的官方 API 地址")
		}
	}
	return base.String(), nil
}

func isCustomLLM(provider string) bool {
	switch provider {
	case "ollama", "openai-compatible", llmOpenAIResponsesCompatible, llmAnthropicCompatible:
		return true
	default:
		return false
	}
}

func llmHTTPClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var (
	llmCloudClient = llmHTTPClient(llmCloudTransport())
	llmTLSClient   = llmHTTPClient(llmDirectTransport(false))
	llmLocalClient = llmHTTPClient(llmDirectTransport(true))
)

func llmCloudTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 0
	return transport
}

func llmClient(setting model.LLMSetting) *http.Client {
	if !isCustomLLM(setting.Provider) {
		return llmCloudClient
	}
	if strings.HasPrefix(setting.BaseURL, "http://") {
		return llmLocalClient
	}
	return llmTLSClient
}

func setLLMHeaders(req *http.Request, setting model.LLMSetting) {
	req.Header.Set("Accept", "application/json")
	switch setting.Provider {
	case "anthropic":
		req.Header.Set("anthropic-version", "2026-10-21")
	case llmAnthropicCompatible:
		req.Header.Set("anthropic-version", "2023-06-01")
		if setting.APIKey != "" {
			req.Header.Set("x-api-key", setting.APIKey)
		}
		return
	}
	if setting.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+setting.APIKey)
	}
}

func llmDirectTransport(localOnly bool) *http.Transport {
	dialer := &net.Dialer{}
	sharedNetwork := netip.MustParsePrefix("100.64.0.0/10")
	metadataIPv6 := netip.MustParseAddr("fd00:ec2::254")
	return &http.Transport{
		ForceAttemptHTTP2: true,
		IdleConnTimeout:   30 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			// Dial a checked IP directly so the connection cannot resolve the hostname again.
			for _, ip := range ips {
				ip = ip.Unmap()
				local := ip.IsLoopback() || ip.IsPrivate()
				if ip == metadataIPv6 || sharedNetwork.Contains(ip) || (!local && (localOnly || !ip.IsGlobalUnicast())) {
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, errors.New("无法连接到允许的模型服务地址")
		},
	}
}

func TestLLMConfig(ctx context.Context, input LLMConfigInput) (LLMTestResult, error) {
	modelID := strings.TrimSpace(input.Model)
	if !validLLMModel(modelID) {
		return LLMTestResult{}, errLLMModelID
	}
	setting, err := prepareLLMSetting(ctx, input)
	if err != nil {
		return LLMTestResult{}, err
	}
	started := time.Now()
	messages := []LLMMessage{{Role: "user", Content: "Reply with OK."}}
	if _, err := requestLLM(ctx, setting, modelID, messages, "", 1024, 20*time.Second); err != nil {
		return LLMTestResult{}, err
	}
	return LLMTestResult{LatencyMS: time.Since(started).Milliseconds()}, nil
}

func ChatLLM(ctx context.Context, userID uint, input LLMChatInput, emit func(kind, delta string) error) (uint64, error) {
	if input.ConfigID == 0 || !validLLMModel(input.Model) {
		return 0, errors.New("请选择已配置的模型")
	}
	lock := Lock.GetLock(fmt.Sprintf("llmChat:%d", userID))
	if !lock.TryLock() {
		return 0, ErrLLMChatBusy
	}
	defer lock.Unlock()
	setting, err := loadLLMSetting(ctx, input.ConfigID)
	if err != nil {
		return 0, err
	}
	modelIndex := slices.IndexFunc(setting.Models, func(configured model.LLMModel) bool {
		return configured.ID == input.Model
	})
	if setting.Id == 0 || modelIndex < 0 {
		return 0, ErrLLMModelRemoved
	}
	revisionMissing := input.Revision == nil && len(input.Messages) > 1
	revisionChanged := input.Revision != nil && *input.Revision != setting.Revision
	if revisionMissing || revisionChanged {
		return 0, ErrLLMChatConflict
	}
	configured := setting.Models[modelIndex]
	if input.ReasoningEffort != "" && !slices.Contains(configured.ReasoningEfforts, input.ReasoningEffort) {
		return 0, errors.New("当前模型不支持所选思考强度")
	}
	if err := validateLLMChat(input.Messages, configured.InputTypes, setting.Provider, input.Model); err != nil {
		return 0, err
	}
	maxOutput := 4096
	switch input.ReasoningEffort {
	case "high":
		maxOutput = 8192
	case "xhigh", "max":
		maxOutput = 16384
	}
	maxOutput = llmOutputLimit(setting.Provider, input.Model, maxOutput)
	prices, err := parseLLMPrices(configured.InputPrice, configured.OutputPrice)
	if err != nil {
		return 0, err
	}
	prepared, err := llmRequestMessages(setting.Provider, input.Messages)
	if err != nil {
		return 0, err
	}
	var usage *llmTokenUsage
	var reservation llmPointReservation
	var reply, reasoning strings.Builder
	forward := emit
	if prices.input.Sign() > 0 || prices.output.Sign() > 0 {
		reservation, maxOutput, err = reserveLLMPoints(ctx, userID, prices, prepared.inputBudget, maxOutput)
		if err != nil {
			return 0, err
		}
		usage = &llmTokenUsage{refreshReservation: reservation.renew}
		forward = func(kind, delta string) error {
			switch kind {
			case "text":
				reply.WriteString(delta)
			case "reasoning":
				reasoning.WriteString(delta)
			}
			return nil
		}
	}
	err = requestLLMStream(ctx, setting, input.Model, prepared, input.ReasoningEffort, maxOutput, usage, forward)
	if usage != nil {
		amount := prices.settledCost(usage, prepared.inputBudget, int64(maxOutput))
		settlement, cancel := context.WithTimeout(context.WithoutCancel(ctx), llmSettlementTimeout)
		settlementErr := reservation.settle(settlement, amount)
		cancel()
		if settlementErr != nil {
			return 0, settlementErr
		}
		if err == nil || errors.Is(err, ErrLLMTruncated) {
			if reasoning.Len() > 0 {
				if emitErr := emit("reasoning", reasoning.String()); emitErr != nil {
					return 0, emitErr
				}
			}
			if reply.Len() > 0 {
				if emitErr := emit("text", reply.String()); emitErr != nil {
					return 0, emitErr
				}
			}
		}
	}
	if err != nil && !errors.Is(err, ErrLLMTruncated) {
		return 0, err
	}
	return setting.Revision, err
}

type llmPrices struct {
	input, output *big.Rat
}

func parseLLMPrices(input, output string) (llmPrices, error) {
	prices := llmPrices{input: new(big.Rat), output: new(big.Rat)}
	for _, price := range []struct {
		value string
		rate  *big.Rat
	}{{input, prices.input}, {output, prices.output}} {
		if price.value != "" {
			if !llmPricePattern.MatchString(price.value) {
				return llmPrices{}, errors.New("模型积分单价无效，请联系管理员")
			}
			price.rate.SetString(price.value)
		}
	}
	return prices, nil
}

func (prices llmPrices) cost(input, output int64) int64 {
	value := new(big.Rat).Mul(prices.input, big.NewRat(input, 1_000_000))
	value.Add(value, new(big.Rat).Mul(prices.output, big.NewRat(output, 1_000_000)))
	var points, remainder big.Int
	points.QuoRem(value.Num(), value.Denom(), &remainder)
	if remainder.Sign() > 0 {
		points.Add(&points, big.NewInt(1))
	}
	if !points.IsInt64() || points.Int64() > maxUserPoints {
		return maxUserPoints + 1
	}
	return points.Int64()
}

func (prices llmPrices) settledCost(usage *llmTokenUsage, input, output int64) int64 {
	if !usage.sawOutput {
		if (usage.input == nil || *usage.input == 0) && (usage.output == nil || *usage.output == 0) {
			return 0
		}
		output = 0
	}
	if usage.input != nil {
		input = *usage.input
	}
	if usage.output != nil {
		output = *usage.output
	}
	return prices.cost(input, output)
}

const llmSettlementTimeout = 5 * time.Second
const llmReservationLifetime = llmStreamIdleTimeout + 2*time.Minute
const llmReservationRefreshInterval = time.Minute

type llmPointReservation struct {
	userID       uint
	id           string
	points       int64
	refreshAfter time.Time
}

func llmDatabaseUnixTime(db *gorm.DB) string {
	switch db.Dialector.Name() {
	case "mysql":
		return "UNIX_TIMESTAMP()"
	case "postgres":
		return "FLOOR(EXTRACT(EPOCH FROM clock_timestamp()))"
	default:
		return "CAST(strftime('%s', 'now') AS INTEGER)"
	}
}

func reserveLLMPoints(ctx context.Context, userID uint, prices llmPrices, input int64, maxOutput int) (llmPointReservation, int, error) {
	if err := RecoverExpiredLLMPoints(ctx, userID); err != nil {
		return llmPointReservation{}, 0, err
	}
	db := DB.WithContext(ctx)
	var user model.User
	if err := db.Select("points", "llm_reservation_id").First(&user, userID).Error; err != nil {
		return llmPointReservation{}, 0, errors.New("无法查询用户积分，请重试")
	}
	if user.LLMReservationID != "" {
		return llmPointReservation{}, 0, ErrLLMChatBusy
	}
	if user.Points <= 0 || prices.cost(input, 1) > user.Points {
		return llmPointReservation{}, 0, errLLMPoints
	}
	if prices.cost(input, int64(maxOutput)) > user.Points {
		maxOutput = sort.Search(maxOutput, func(output int) bool {
			return prices.cost(input, int64(output)) > user.Points
		}) - 1
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return llmPointReservation{}, 0, errors.New("无法创建积分预扣，请重试")
	}
	reservation := llmPointReservation{
		userID: userID, id: id.String(), points: prices.cost(input, int64(maxOutput)),
		refreshAfter: time.Now().Add(llmReservationRefreshInterval),
	}
	result := db.Model(&model.User{}).Where("id = ? AND llm_reservation_id = '' AND points >= ?", userID, reservation.points).
		UpdateColumns(map[string]any{
			"points":                 gorm.Expr("points - ?", reservation.points),
			"llm_reserved_points":    reservation.points,
			"llm_reservation_id":     reservation.id,
			"llm_reservation_expiry": gorm.Expr(llmDatabaseUnixTime(db)+" + ?", int64(llmReservationLifetime/time.Second)),
		})
	if result.Error != nil {
		return llmPointReservation{}, 0, errors.New("积分预扣失败，请重试")
	}
	if result.RowsAffected != 1 {
		return llmPointReservation{}, 0, errors.New("积分余额或正在进行的对话已变更，请重试")
	}
	return reservation, maxOutput, nil
}

func (reservation *llmPointReservation) active(ctx context.Context) *gorm.DB {
	db := DB.WithContext(ctx)
	return db.Model(&model.User{}).Where("id = ? AND llm_reservation_id = ? AND llm_reservation_expiry > "+llmDatabaseUnixTime(db),
		reservation.userID, reservation.id)
}

func (reservation *llmPointReservation) renew(ctx context.Context) error {
	now := time.Now()
	if now.Before(reservation.refreshAfter) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := reservation.active(ctx).UpdateColumn("llm_reservation_expiry",
		gorm.Expr(llmDatabaseUnixTime(DB)+" + ?", int64(llmReservationLifetime/time.Second)))
	if result.Error != nil {
		return errors.New("积分预扣续期失败，请重试")
	}
	if result.RowsAffected != 1 {
		return errLLMPointsExpired
	}
	reservation.refreshAfter = now.Add(llmReservationRefreshInterval)
	return nil
}

func (reservation *llmPointReservation) settle(ctx context.Context, amount int64) error {
	if amount <= maxUserPoints {
		query := reservation.active(ctx)
		if amount > reservation.points {
			query = query.Where("points >= ?", amount-reservation.points)
		}
		result := clearLLMReservation(query, gorm.Expr("points + ?", reservation.points-amount))
		if result.Error != nil {
			return errors.New("积分结算失败，请重试")
		}
		if result.RowsAffected == 1 {
			return nil
		}
	}
	if amount > reservation.points {
		result := clearLLMReservation(reservation.active(ctx), gorm.Expr("points + llm_reserved_points"))
		if result.Error != nil {
			return errors.New("积分退款失败，请重试")
		}
		if result.RowsAffected == 1 {
			return errLLMPoints
		}
	}
	return errLLMPointsExpired
}

func RecoverExpiredLLMPoints(ctx context.Context, userID uint) error {
	db := DB.WithContext(ctx)
	query := db.Model(&model.User{}).Where("llm_reservation_expiry > 0 AND llm_reservation_expiry <= " + llmDatabaseUnixTime(db))
	if userID != 0 {
		query = query.Where("id = ?", userID)
	}
	if err := clearLLMReservation(query, gorm.Expr("points + llm_reserved_points")).Error; err != nil {
		return errors.New("积分预扣恢复失败，请重试")
	}
	return nil
}

func clearLLMReservation(query *gorm.DB, points clause.Expr) *gorm.DB {
	// MySQL evaluates same-row assignments left to right. Apply the credit before clearing the reserve.
	return query.Clauses(clause.Set{
		{Column: clause.Column{Name: "points"}, Value: points},
		{Column: clause.Column{Name: "llm_reserved_points"}, Value: 0},
		{Column: clause.Column{Name: "llm_reservation_id"}, Value: ""},
		{Column: clause.Column{Name: "llm_reservation_expiry"}, Value: 0},
	}).UpdateColumns(map[string]any{})
}

type llmAttachmentBudget struct {
	count int
	bytes int64
}

// The API and model list share an inclusive raw-byte limit. Four Base64 bytes
// encode three raw bytes. Qwen requires strictly less than 10 MB after encoding.
func llmImageByteLimit(provider, modelID string) int {
	const encodedLimit = 10_000_000
	switch provider {
	case "anthropic", llmAnthropicCompatible:
		return encodedLimit / 4 * 3
	case "qwen":
		id := strings.ToLower(modelID)
		if strings.HasPrefix(id, "qwen3.5-omni-") || strings.HasPrefix(id, "qwen3-omni-flash") {
			return (encodedLimit - 1) / 4 * 3
		}
	}
	return 0
}

func (b *llmAttachmentBudget) add(data string, imageLimit int) error {
	b.count++
	if b.count > 6 {
		return errors.New("每次请求最多包含 6 个附件")
	}
	if imageLimit > 0 && len(data) > base64.StdEncoding.EncodedLen(imageLimit) {
		return errors.New("图片编码后超过当前模型的大小限制，请缩小图片")
	}
	size, err := io.Copy(io.Discard, io.LimitReader(base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(data)), (8<<20)+1))
	if err != nil || size == 0 {
		return errors.New("附件数据无效，请重新添加文件")
	}
	if size > 8<<20 {
		return errors.New("单个附件不能超过 8 MiB")
	}
	b.bytes += size
	if b.bytes > 16<<20 {
		return errors.New("附件总大小不能超过 16 MiB")
	}
	return nil
}

func validateLLMChat(messages []LLMMessage, inputTypes []string, provider, modelID string) error {
	if len(messages) > 25 || len(messages)%2 == 0 {
		return errors.New("请发送有效的对话消息")
	}
	allowedFormats := llmModelAttachmentFormats(provider, inputTypes)
	totalBytes, reasoningBytes := 0, 0
	var attachments llmAttachmentBudget
	for i, message := range messages {
		expectedRole := "user"
		if i%2 != 0 {
			expectedRole = "assistant"
		}
		hasText := strings.TrimSpace(message.Content) != ""
		if message.Role != expectedRole || (!hasText && len(message.Attachments) == 0) ||
			(message.Role == "user" && message.ReasoningContent != "") ||
			(message.Role == "assistant" && len(message.Attachments) > 0) {
			return errors.New("请发送有效的对话消息")
		}
		for _, attachment := range message.Attachments {
			mimeType, allowed := allowedFormats[llmAttachmentExtension(attachment.Name)]
			if !allowed || mimeType != attachment.MIMEType {
				return errors.New("附件格式无效，或当前模型不支持该格式")
			}
			limit := 0
			if strings.HasPrefix(mimeType, "image/") {
				limit = llmImageByteLimit(provider, modelID)
			}
			if err := attachments.add(attachment.Data, limit); err != nil {
				return err
			}
		}
		totalBytes += len(message.Content)
		reasoningBytes += len(message.ReasoningContent)
		if totalBytes > 48000 || reasoningBytes > 512<<10 || utf8.RuneCountInString(message.Content) > 6000 {
			return errors.New("对话内容过长，请缩短消息或开启新对话")
		}
	}
	return nil
}

var llmAttachmentFormats = map[string]struct{ kind, mimeType string }{
	".jpg": {"image", "image/jpeg"}, ".jpeg": {"image", "image/jpeg"}, ".png": {"image", "image/png"},
	".gif": {"image", "image/gif"}, ".webp": {"image", "image/webp"},
	".mp3": {"audio", "audio/mpeg"}, ".wav": {"audio", "audio/wav"}, ".m4a": {"audio", "audio/mp4"},
	".aac": {"audio", "audio/aac"}, ".ogg": {"audio", "audio/ogg"}, ".flac": {"audio", "audio/flac"},
	".mp4": {"video", "video/mp4"}, ".mov": {"video", "video/quicktime"}, ".webm": {"video", "video/webm"},
	".mpeg": {"video", "video/mpeg"}, ".mpg": {"video", "video/mpeg"},
	".pdf":  {"pdf", "application/pdf"},
	".docx": {"office", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
	".xlsx": {"office", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	".pptx": {"office", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	".odt":  {"opendocument", "application/vnd.oasis.opendocument.text"},
	".ods":  {"opendocument", "application/vnd.oasis.opendocument.spreadsheet"},
	".odp":  {"opendocument", "application/vnd.oasis.opendocument.presentation"},
}

func llmAttachmentExtension(name string) string {
	if strings.TrimSpace(name) == "" || len(name) > 255 || strings.ContainsAny(name, `/\`) ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return strings.ToLower(path.Ext(name))
}

func requestLLM(ctx context.Context, setting model.LLMSetting, modelID string, messages []LLMMessage, reasoningEffort string, maxOutput int, timeout time.Duration) (LLMMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	input, err := llmRequestMessages(setting.Provider, messages)
	if err != nil {
		return LLMMessage{}, err
	}
	if llmQwenOmni(setting.Provider, modelID) {
		var content strings.Builder
		err := requestLLMStream(ctx, setting, modelID, input, reasoningEffort, maxOutput, nil, func(kind, delta string) error {
			if kind == "text" {
				content.WriteString(delta)
			}
			return nil
		})
		return LLMMessage{Role: "assistant", Content: content.String()}, err
	}
	data, err := llmRequestPayload(setting.Provider, modelID, input, reasoningEffort, maxOutput, false, false)
	if err != nil {
		return LLMMessage{}, err
	}
	resp, err := openLLMResponse(ctx, setting, input.endpoint, data, false)
	if err != nil {
		return LLMMessage{}, err
	}
	defer resp.Body.Close()
	return readLLMReply(resp.Body, input.endpoint, setting.Provider == "kimi", nil)
}

func llmRequestPayload(provider, modelID string, input llmRequestInput, reasoningEffort string, maxOutput int, stream, includeUsage bool) ([]byte, error) {
	messageField := "messages"
	body := map[string]any{"model": modelID}
	if stream {
		body["stream"] = true
	}
	if llmQwenOmni(provider, modelID) {
		body["modalities"] = []string{"text"}
	}
	if err := setLLMReasoning(body, provider, modelID, input.endpoint, reasoningEffort, maxOutput); err != nil {
		return nil, err
	}
	switch input.endpoint {
	case "/responses":
		messageField = "input"
		body["store"] = false
		body["max_output_tokens"] = maxOutput
	case "/messages":
		body["max_tokens"] = maxOutput
	case "/chat/completions":
		if err := setLLMChatOutput(body, provider, modelID, maxOutput, includeUsage); err != nil {
			return nil, err
		}
		if stream && includeUsage {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	body[messageField] = input.messages
	data, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("无法构造模型请求")
	}
	return data, nil
}

func llmOutputLimit(provider, modelID string, requested int) int {
	id := strings.ToLower(modelID)
	if provider == "qwen" && (id == "qwen-max" || strings.HasPrefix(id, "qwen-max-")) {
		return min(requested, 8192)
	}
	return requested
}

// Bailian supports the combined limit from Qwen 3.5 Plus/Flash and 3.7 Max,
// GLM 5, Kimi K2.5, MiniMax M2.5 and DeepSeek V4 onward. Only ZHIPU
// and MiniMax also support this parameter on their direct routes.
var llmQwenCompletionLimit = regexp.MustCompile(`^(?:qwen(?:3\.[5-9]|[4-9])-(?:plus|flash)|qwen(?:3\.[7-9]|[4-9])-max|(?:zhipu/)?glm-5|kimi-k(?:2\.[5-9]|3)|(?:minimax/)?minimax-m(?:2\.[5-9]|[34])|deepseek-v4)(?:[.-]|$)`)
var llmQwenSeparateThinking = regexp.MustCompile(`^qwen(?:(?:3\.[5-8]|4)-[0-9]|3\.8-omni-flash|3(?:-vl)?-[0-9].*-thinking)`)

func setLLMChatOutput(body map[string]any, provider, modelID string, maxOutput int, metered bool) error {
	limit := "max_tokens"
	family := strings.ToLower(modelID)
	switch provider {
	case "doubao", "kimi", "minimax":
		limit = "max_completion_tokens"
	case "qwen":
		if llmQwenCompletionLimit.MatchString(family) {
			limit = "max_completion_tokens"
		} else if metered && llmQwenSeparateThinking.MatchString(family) {
			// max_tokens covers only the answer. Share the reservation with
			// thinking_budget, which cannot be sent alongside reasoning_effort.
			effort := body["reasoning_effort"]
			delete(body, "reasoning_effort")
			if effort == "none" {
				body["enable_thinking"] = false
			} else {
				budget := maxOutput / 2
				if budget == 0 {
					return errLLMPoints
				}
				if effort == "minimal" || effort == "low" {
					budget = min(budget, 4096)
				}
				body["thinking_budget"] = budget
				maxOutput -= budget
			}
		}
	}
	body[limit] = maxOutput
	family = strings.TrimPrefix(family, "minimax/")
	if provider == "minimax" || provider == "qwen" && (strings.HasPrefix(family, "minimax-m4") || strings.HasPrefix(family, "minimax-m3")) {
		body["reasoning_split"] = true
	}
	return nil
}

func llmQwenOmni(provider, modelID string) bool {
	modelID = strings.ToLower(modelID)
	return provider == "qwen" && strings.HasPrefix(modelID, "qwen") && strings.Contains(modelID, "-omni-")
}

func openLLMResponse(ctx context.Context, setting model.LLMSetting, endpoint string, data []byte, stream bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, setting.BaseURL+endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("API 地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	setLLMHeaders(req, setting)
	if stream {
		req.Header.Set("Accept", "text/event-stream, application/json")
	}
	resp, err := llmClient(setting).Do(req)
	if err != nil {
		return nil, llmConnectionError(err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}

	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("大模型服务拒绝鉴权，请检查 API Key 和模型使用权限")
	case http.StatusNotFound:
		return nil, errors.New("大模型服务返回 404，请检查 API 地址和模型 ID")
	case http.StatusTooManyRequests:
		return nil, errors.New("大模型服务限流或额度不足，请检查服务商账户")
	default:
		return nil, fmt.Errorf("大模型服务返回 HTTP %d，请检查服务商配置", resp.StatusCode)
	}
}

const maxLLMResponseSize = 1 << 20

func readLLMReply(body io.Reader, endpoint string, preserveReasoning bool, usage *llmTokenUsage) (LLMMessage, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxLLMResponseSize+1))
	if err != nil {
		return LLMMessage{}, llmConnectionError(err)
	}
	if len(data) <= maxLLMResponseSize {
		usage.observe(data)
		if reply, err := llmReply(endpoint, preserveReasoning, data); reply.Content != "" || err != nil {
			return reply, err
		}
	}
	if strings.HasPrefix(http.DetectContentType(data), "text/html") {
		return LLMMessage{}, errors.New("大模型 API 返回了网页，请检查 API 基础地址")
	}
	return LLMMessage{}, errLLMEmptyReply
}

func llmConnectionError(err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New("大模型请求超时，请检查服务端网络或模型响应速度")
	}
	return errors.New("无法完成大模型服务请求，请检查 API 地址、网络或 TLS 证书")
}

func llmReply(endpoint string, preserveReasoning bool, data []byte) (LLMMessage, error) {
	type textBlock struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	}
	var result struct {
		Error             json.RawMessage      `json:"error"`
		Status            string               `json:"status"`
		StopReason        string               `json:"stop_reason"`
		IncompleteDetails llmIncompleteDetails `json:"incomplete_details"`
		Choices           []struct {
			Message      LLMMessage `json:"message"`
			FinishReason string     `json:"finish_reason"`
		}
		Content []textBlock
		Output  []struct {
			Type    string `json:"type"`
			Content []textBlock
			Summary []textBlock
		}
	}
	if json.Unmarshal(data, &result) != nil || (result.Error != nil && string(result.Error) != "null") {
		return LLMMessage{}, nil
	}
	var text strings.Builder
	var thinking []string
	var stopErr error
	switch endpoint {
	case "/messages":
		stopErr = llmStopError(result.StopReason)
		if stopErr != nil && !errors.Is(stopErr, ErrLLMTruncated) {
			return LLMMessage{}, stopErr
		}
		for _, block := range result.Content {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "thinking":
				if summary := strings.TrimSpace(block.Thinking); summary != "" {
					thinking = append(thinking, summary)
				}
			}
		}
	case "/responses":
		if result.Status == "incomplete" && result.IncompleteDetails.Reason == "max_output_tokens" {
			stopErr = ErrLLMTruncated
		} else if result.Status != "" && result.Status != "completed" {
			return LLMMessage{}, nil
		}
		for _, message := range result.Output {
			switch message.Type {
			case "message":
				for _, block := range message.Content {
					if block.Type == "output_text" {
						text.WriteString(block.Text)
					}
				}
			case "reasoning":
				before := len(thinking)
				for _, block := range message.Summary {
					if summary := strings.TrimSpace(block.Text); block.Type == "summary_text" && summary != "" {
						thinking = append(thinking, summary)
					}
				}
				if before == len(thinking) {
					for _, block := range message.Content {
						if thought := strings.TrimSpace(block.Text); block.Type == "reasoning_text" && thought != "" {
							thinking = append(thinking, thought)
						}
					}
				}
			}
		}
	default:
		for _, choice := range result.Choices {
			stopErr = llmStopError(choice.FinishReason)
			if stopErr != nil && !errors.Is(stopErr, ErrLLMTruncated) {
				continue
			}
			if reply := strings.TrimSpace(choice.Message.Content); reply != "" {
				if preserveReasoning {
					return choice.Message, stopErr
				}
				return LLMMessage{Content: reply, ReasoningContent: strings.TrimSpace(choice.Message.ReasoningContent)}, stopErr
			}
		}
	}
	if text := strings.TrimSpace(text.String()); text != "" {
		return LLMMessage{Content: text, ReasoningContent: strings.Join(thinking, "\n\n")}, stopErr
	}
	return LLMMessage{}, nil
}
