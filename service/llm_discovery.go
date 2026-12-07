package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

type LLMDiscoveryResult struct {
	Models []LLMDetectedModel `json:"models"`
}

type LLMDetectedModel struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type llmCatalogEntry struct {
	ID                string   `json:"id"`
	Model             string   `json:"model"`
	Name              string   `json:"name"`
	DisplayName       string   `json:"display_name"`
	GeminiDisplayName string   `json:"displayName"`
	GenerationMethods []string `json:"supportedGenerationMethods"`
	Modalities        struct {
		Output []string `json:"output_modalities"`
	} `json:"modalities"`
}

type llmCatalogPage struct {
	Data          []llmCatalogEntry `json:"data"`
	Models        []llmCatalogEntry `json:"models"`
	HasMore       bool              `json:"has_more"`
	LastID        string            `json:"last_id"`
	NextPageToken string            `json:"nextPageToken"`
	Success       *bool             `json:"success"`
	Output        *struct {
		Total  int               `json:"total"`
		Models []llmCatalogEntry `json:"models"`
	} `json:"output"`
	Error json.RawMessage `json:"error"`
}

const llmCatalogPageSize = 100

var (
	errLLMCatalogShape   = errors.New("服务商未返回有效的模型列表，可手动填写模型 ID")
	errLLMCatalogMissing = errors.New("当前 API 地址未提供模型列表，可手动填写模型 ID")
)

func DiscoverLLMModels(ctx context.Context, input LLMConfigInput) (LLMDiscoveryResult, error) {
	setting, err := prepareLLMSetting(ctx, input)
	if err != nil {
		return LLMDiscoveryResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	models := make([]LLMDetectedModel, 0)
	seenModels := make(map[string]struct{})
	seenCursors := make(map[string]struct{})
	cursor := ""
	for page := 1; page <= 20; page++ {
		catalog, err := fetchLLMCatalog(ctx, setting, page, cursor)
		if err != nil {
			return LLMDiscoveryResult{}, err
		}
		entries, next, err := catalog.entries(setting.Provider, page)
		if err != nil {
			return LLMDiscoveryResult{}, err
		}
		for _, entry := range entries {
			detected := entry.detectedModel(setting.Provider)
			if !validLLMModel(detected.ID) {
				continue
			}
			if _, exists := seenModels[detected.ID]; exists {
				continue
			}
			seenModels[detected.ID] = struct{}{}
			models = append(models, detected)
		}
		if next == "" {
			return LLMDiscoveryResult{Models: models}, nil
		}
		if _, exists := seenCursors[next]; exists {
			return LLMDiscoveryResult{}, errLLMCatalogShape
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return LLMDiscoveryResult{}, errors.New("服务商模型目录页数过多，可手动填写模型 ID")
}

func fetchLLMCatalog(ctx context.Context, setting model.LLMSetting, page int, cursor string) (llmCatalogPage, error) {
	endpoint := setting.BaseURL + "/models"
	query := url.Values{}
	switch setting.Provider {
	case "anthropic", llmAnthropicCompatible:
		query.Set("limit", strconv.Itoa(llmCatalogPageSize))
		if cursor != "" {
			query.Set("after_id", cursor)
		}
	case "gemini":
		endpoint = strings.TrimSuffix(setting.BaseURL, "/openai") + "/models"
		query.Set("pageSize", strconv.Itoa(llmCatalogPageSize))
		if cursor != "" {
			query.Set("pageToken", cursor)
		}
	case "grok":
		endpoint = setting.BaseURL + "/language-models"
	case "qwen":
		endpoint = strings.TrimSuffix(setting.BaseURL, "/compatible-mode/v1") + "/api/v1/models"
		query.Set("capabilities", "TG")
		query.Set("language", "zh-CN")
		query.Set("page_no", strconv.Itoa(page))
		query.Set("page_size", strconv.Itoa(llmCatalogPageSize))
	}
	if len(query) != 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return llmCatalogPage{}, errors.New("模型列表地址无效")
	}
	setLLMHeaders(req, setting)
	if setting.Provider == "gemini" {
		req.Header.Del("Authorization")
		req.Header.Set("x-goog-api-key", setting.APIKey)
	}
	resp, err := llmClient(setting).Do(req)
	if err != nil {
		return llmCatalogPage{}, llmConnectionError(err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return llmCatalogPage{}, errors.New("模型列表鉴权失败，请检查 API Key 和目录访问权限")
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return llmCatalogPage{}, errLLMCatalogMissing
	case http.StatusTooManyRequests:
		return llmCatalogPage{}, errors.New("模型列表请求受到服务商限流，请稍后重试")
	}
	if resp.StatusCode != http.StatusOK {
		return llmCatalogPage{}, fmt.Errorf("模型列表请求失败，服务商返回 HTTP %d", resp.StatusCode)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return llmCatalogPage{}, llmConnectionError(err)
	}
	var catalog llmCatalogPage
	if len(data) > limit || json.Unmarshal(data, &catalog) != nil ||
		(catalog.Error != nil && string(catalog.Error) != "null") ||
		(catalog.Success != nil && !*catalog.Success) || (isCustomLLM(setting.Provider) && catalog.Data == nil) {
		return llmCatalogPage{}, errLLMCatalogShape
	}
	return catalog, nil
}

func (catalog llmCatalogPage) entries(provider string, page int) ([]llmCatalogEntry, string, error) {
	entries := catalog.Data
	next := ""
	switch provider {
	case "anthropic", llmAnthropicCompatible:
		if catalog.HasMore {
			next = catalog.LastID
			if next == "" {
				return nil, "", errLLMCatalogShape
			}
		}
	case "gemini":
		entries, next = catalog.Models, catalog.NextPageToken
	case "grok":
		entries = catalog.Models
	case "qwen":
		if catalog.Output == nil {
			return nil, "", errLLMCatalogShape
		}
		entries = catalog.Output.Models
		if catalog.Output.Total > page*llmCatalogPageSize {
			next = strconv.Itoa(page + 1)
		}
	}
	if entries == nil {
		return nil, "", errLLMCatalogShape
	}
	return entries, next, nil
}

func (entry llmCatalogEntry) detectedModel(provider string) LLMDetectedModel {
	id, name := entry.ID, entry.DisplayName
	if name == "" {
		name = entry.Name
	}
	switch provider {
	case "gemini":
		if !slices.Contains(entry.GenerationMethods, "generateContent") {
			return LLMDetectedModel{}
		}
		id, name = strings.TrimPrefix(entry.Name, "models/"), entry.GeminiDisplayName
	case "qwen":
		id, name = entry.Model, entry.Name
	case "doubao":
		if len(entry.Modalities.Output) > 0 && !slices.Contains(entry.Modalities.Output, "text") {
			return LLMDetectedModel{}
		}
	}
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if name == id || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		name = ""
	}
	return LLMDetectedModel{ID: id, Name: name}
}
